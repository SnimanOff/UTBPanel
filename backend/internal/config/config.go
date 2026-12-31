// Package config loads settings for edge, core and panel.
//
// Sources, highest priority first: environment (prefix TGPANEL_), an
// optional YAML file (TGPANEL_CONFIG or --config), built-in defaults.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const envPrefix = "TGPANEL_"

// Common settings shared by all three processes.
type Common struct {
	LogLevel  string `yaml:"log_level" env:"LOG_LEVEL"`
	LogFormat string `yaml:"log_format" env:"LOG_FORMAT"` // text | json
	RunDir    string `yaml:"run_dir" env:"RUN_DIR"`       // shared sockets
	// PublicAddr is the domain or IP Telegram and gate use to reach the server.
	PublicAddr string `yaml:"public_addr" env:"PUBLIC_ADDR"`
	Dev        bool   `yaml:"dev" env:"DEV"`
	// SocketGID is the group given to sockets so that the edge and panel
	// containers (other users, same group) can connect; -1 keeps the default.
	SocketGID int `yaml:"socket_gid" env:"SOCKET_GID"`
}

// Edge is the gatekeeper: the only process exposed to the internet.
type Edge struct {
	Common      `yaml:",inline"`
	DataDir     string   `yaml:"data_dir" env:"EDGE_DATA_DIR"`
	ListenTLS   string   `yaml:"listen_tls" env:"EDGE_LISTEN_TLS"`
	ListenHTTP  string   `yaml:"listen_http" env:"EDGE_LISTEN_HTTP"`
	Domain      string   `yaml:"domain" env:"DOMAIN"` // Let's Encrypt; empty = self-signed
	TelegramIPs []string `yaml:"telegram_ips" env:"TELEGRAM_IPS"`
	MaxBody     ByteSize `yaml:"max_body" env:"EDGE_MAX_BODY"`
	// ACMEEmail is the optional contact address for ACME account registration.
	ACMEEmail string `yaml:"acme_email" env:"ACME_EMAIL"`
	// ACMEStaging uses the staging CA and its separate cache for testing.
	ACMEStaging bool `yaml:"acme_staging" env:"ACME_STAGING"`
}

// Core runs bots and owns secrets.
type Core struct {
	Common      `yaml:",inline"`
	DataDir     string `yaml:"data_dir" env:"CORE_DATA_DIR"`
	KeysDir     string `yaml:"keys_dir" env:"KEYS_DIR"`
	HostProc    string `yaml:"host_proc" env:"HOST_PROC"`
	WebhookPort int    `yaml:"webhook_port" env:"WEBHOOK_PORT"` // public edge port in WEBHOOK_URL
	// EdgeUID and PanelUID authenticate the corresponding Unix socket roles.
	EdgeUID  int `yaml:"edge_uid" env:"EDGE_UID"`
	PanelUID int `yaml:"panel_uid" env:"PANEL_UID"`
	// Domain is the edge's Let's Encrypt domain; Mini Apps of bots live on
	// its subdomains. Empty = no Mini Apps.
	Domain          string        `yaml:"domain" env:"DOMAIN"`
	BotPortFirst    int           `yaml:"bot_port_first" env:"BOT_PORT_FIRST"`
	BotPortLast     int           `yaml:"bot_port_last" env:"BOT_PORT_LAST"`
	SDKReadyTimeout time.Duration `yaml:"sdk_ready_timeout" env:"SDK_READY_TIMEOUT"`
	SDKQueryTimeout time.Duration `yaml:"sdk_query_timeout" env:"SDK_QUERY_TIMEOUT"`
	// TelegramAPI is the Bot API address; tests point it to a fake.
	TelegramAPI string `yaml:"telegram_api" env:"TELEGRAM_API"`
	// ServiceErrorPct: share of failed connections (over 5 min) that marks
	// an external service as down.
	ServiceErrorPct int    `yaml:"service_error_pct" env:"SERVICE_ERROR_PCT"`
	Limits          Limits `yaml:"limits"`
}

// Limits are default per-bot resource limits.
type Limits struct {
	Memory     ByteSize `yaml:"memory" env:"LIMIT_MEMORY"`
	File       ByteSize `yaml:"file" env:"LIMIT_FILE"`
	FilesTotal ByteSize `yaml:"files_total" env:"LIMIT_FILES_TOTAL"`
	OpenFiles  int      `yaml:"open_files" env:"LIMIT_OPEN_FILES"`
	Threads    int      `yaml:"threads" env:"LIMIT_THREADS"`
}

// Panel serves the UI, API and MCP.
type Panel struct {
	Common  `yaml:",inline"`
	DataDir string `yaml:"data_dir" env:"PANEL_DATA_DIR"`
	Listen  string `yaml:"listen" env:"PANEL_LISTEN"`
	DevAddr string `yaml:"dev_addr" env:"PANEL_DEV_ADDR"`
	WebDir  string `yaml:"web_dir" env:"WEB_DIR"`
	GateExe string `yaml:"gate_exe" env:"GATE_EXE"`
	// Domain enables the passkey listener (WebAuthn needs a domain and a
	// trusted certificate, which the edge gets from Let's Encrypt).
	Domain    string `yaml:"domain" env:"DOMAIN"`
	WebListen string `yaml:"web_listen" env:"WEB_LISTEN"`
	CodexMCP  bool   `yaml:"codex_mcp" env:"CODEX_MCP"`
}

func defaultCommon() Common {
	return Common{LogLevel: "info", LogFormat: "json", RunDir: "/run/tgpanel", SocketGID: -1}
}

// DefaultEdge returns edge defaults.
func DefaultEdge() Edge {
	return Edge{
		Common:      defaultCommon(),
		DataDir:     "/data/edge",
		ListenTLS:   ":8443",
		ListenHTTP:  ":80",
		TelegramIPs: []string{"149.154.160.0/20", "91.108.4.0/22"},
		MaxBody:     1 << 20,
	}
}

// DefaultCore returns core defaults.
func DefaultCore() Core {
	return Core{
		Common:          defaultCommon(),
		DataDir:         "/data/core",
		KeysDir:         "/keys",
		HostProc:        "/host/proc",
		WebhookPort:     8443,
		EdgeUID:         1001,
		PanelUID:        1002,
		BotPortFirst:    20000,
		BotPortLast:     29999,
		SDKReadyTimeout: time.Minute,
		SDKQueryTimeout: 30 * time.Second,
		TelegramAPI:     "https://api.telegram.org",
		ServiceErrorPct: 20,
		Limits: Limits{
			Memory:     256 << 20,
			File:       1 << 30,
			FilesTotal: 2 << 30,
			OpenFiles:  4096,
			Threads:    1024,
		},
	}
}

// DefaultPanel returns panel defaults.
func DefaultPanel() Panel {
	return Panel{
		Common:    defaultCommon(),
		DataDir:   "/data/panel",
		Listen:    ":443",
		DevAddr:   "127.0.0.1:8080",
		WebDir:    "/srv/web",
		GateExe:   "/srv/gate/gate.exe",
		WebListen: ":9443",
	}
}

// Load fills cfg (a pointer to Edge, Core or Panel holding defaults) from
// the YAML file at path (optional) and then from the environment.
func Load(cfg any, path string) error {
	if path == "" {
		path = os.Getenv(envPrefix + "CONFIG")
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("config file: %w", err)
		}
		if err := yaml.Unmarshal(b, cfg); err != nil {
			return fmt.Errorf("config file %s: %w", path, err)
		}
	}
	if err := fromEnv(reflect.ValueOf(cfg).Elem()); err != nil {
		return err
	}
	if n, ok := cfg.(interface{ normalize() }); ok {
		n.normalize()
	}
	if v, ok := cfg.(interface{ Validate() error }); ok {
		return v.Validate()
	}
	return nil
}

func fromEnv(v reflect.Value) error {
	t := v.Type()
	for i := range t.NumField() {
		f, fv := t.Field(i), v.Field(i)
		if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[ByteSize]() {
			if err := fromEnv(fv); err != nil {
				return err
			}
			continue
		}
		name := f.Tag.Get("env")
		if name == "" {
			continue
		}
		raw, ok := os.LookupEnv(envPrefix + name)
		if !ok {
			continue
		}
		if err := setValue(fv, raw); err != nil {
			return fmt.Errorf("%s%s: %w", envPrefix, name, err)
		}
	}
	return nil
}

func setValue(v reflect.Value, raw string) error {
	switch p := v.Addr().Interface().(type) {
	case *string:
		*p = raw
	case *bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		*p = b
	case *int:
		n, err := strconv.Atoi(raw)
		if err != nil {
			return err
		}
		*p = n
	case *time.Duration:
		d, err := time.ParseDuration(raw)
		if err != nil {
			return err
		}
		*p = d
	case *ByteSize:
		return p.Set(raw)
	case *[]string:
		*p = nil
		for s := range strings.SplitSeq(raw, ",") {
			if s = strings.TrimSpace(s); s != "" {
				*p = append(*p, s)
			}
		}
	default:
		return fmt.Errorf("unsupported type %s", v.Type())
	}
	return nil
}

func (c Common) validate() error {
	var errs []error
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("log_level: %q is not one of debug, info, warn, error", c.LogLevel))
	}
	if c.LogFormat != "text" && c.LogFormat != "json" {
		errs = append(errs, fmt.Errorf("log_format: %q is not text or json", c.LogFormat))
	}
	if c.RunDir == "" {
		errs = append(errs, errors.New("run_dir: must be set"))
	}
	return errors.Join(errs...)
}

func validAddr(name, addr string) error {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return fmt.Errorf("%s: %q is not host:port", name, addr)
	}
	return nil
}

// hostnameRe matches a DNS name: labels of letters, digits and inner dashes.
var hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

// normalizeHost trims spaces and the root dot from a host name.
func normalizeHost(s string) string {
	return strings.TrimSuffix(strings.TrimSpace(s), ".")
}

// normalize tidies the values typed by hand. A DOMAIN with a capital letter
// or a trailing dot silently breaks the Let's Encrypt host policy, so it is
// folded before validation.
func (c *Edge) normalize() {
	c.PublicAddr = normalizeHost(c.PublicAddr)
	c.Domain = strings.ToLower(normalizeHost(c.Domain))
	c.ACMEEmail = strings.TrimSpace(c.ACMEEmail)
}

func (c *Core) normalize() {
	c.PublicAddr = normalizeHost(c.PublicAddr)
	c.Domain = strings.ToLower(normalizeHost(c.Domain))
}

func (c *Panel) normalize() {
	c.PublicAddr = normalizeHost(c.PublicAddr)
	c.Domain = strings.ToLower(normalizeHost(c.Domain))
}

// validHostName reports whether s is an IP address or a DNS name without a
// scheme or a port: exactly what PUBLIC_ADDR may hold.
func validHostName(s string) error {
	if net.ParseIP(s) != nil {
		return nil
	}
	if !hostnameRe.MatchString(s) {
		return fmt.Errorf("%q is not a host name or an IP address (no scheme, no port)", s)
	}
	return nil
}

// validDomain checks a name Let's Encrypt can issue a certificate for.
func validDomain(s string) error {
	if net.ParseIP(s) != nil {
		return fmt.Errorf("%q is an IP address; a domain name is required", s)
	}
	if !strings.Contains(s, ".") {
		return fmt.Errorf("%q has no dot: a certificate is issued only for a name with a dot", s)
	}
	if len(s) > 253 {
		return fmt.Errorf("%q is longer than 253 characters", s)
	}
	return validHostName(s)
}

// Validate checks edge settings.
func (c Edge) Validate() error {
	errs := []error{c.Common.validate(), validAddr("listen_tls", c.ListenTLS)}
	if c.Domain != "" {
		errs = append(errs, validAddr("listen_http", c.ListenHTTP))
	}
	if c.DataDir == "" {
		errs = append(errs, errors.New("data_dir: must be set"))
	}
	if len(c.TelegramIPs) == 0 {
		errs = append(errs, errors.New("telegram_ips: at least one range is required"))
	}
	for _, s := range c.TelegramIPs {
		if _, err := netip.ParsePrefix(s); err != nil {
			errs = append(errs, fmt.Errorf("telegram_ips: %q is not a CIDR range", s))
		}
	}
	if c.MaxBody <= 0 {
		errs = append(errs, errors.New("max_body: must be positive"))
	}
	if c.PublicAddr != "" {
		if err := validHostName(c.PublicAddr); err != nil {
			errs = append(errs, fmt.Errorf("public_addr: %w", err))
		}
	}
	if c.Domain != "" {
		if err := validDomain(c.Domain); err != nil {
			errs = append(errs, fmt.Errorf("domain: %w", err))
		} else if c.PublicAddr == "" {
			errs = append(errs, errors.New("public_addr: required with DOMAIN: Telegram reaches the webhook by this name"))
		} else if !strings.EqualFold(c.PublicAddr, c.Domain) {
			errs = append(errs, fmt.Errorf("public_addr: %q must match domain %q for webhook TLS", c.PublicAddr, c.Domain))
		}
	}
	return errors.Join(errs...)
}

// TelegramPrefixes returns parsed Telegram ranges; call after Validate.
func (c Edge) TelegramPrefixes() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(c.TelegramIPs))
	for _, s := range c.TelegramIPs {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// Validate checks core settings.
func (c Core) Validate() error {
	errs := []error{c.Common.validate()}
	if c.EdgeUID < 0 || c.PanelUID < 0 || c.EdgeUID == c.PanelUID || uint64(c.EdgeUID) >= 1<<32 || uint64(c.PanelUID) >= 1<<32 {
		errs = append(errs, errors.New("edge_uid and panel_uid must be distinct Unix user IDs"))
	}
	if c.SDKReadyTimeout <= 0 {
		errs = append(errs, errors.New("sdk_ready_timeout: must be positive"))
	}
	if c.SDKQueryTimeout <= 0 {
		errs = append(errs, errors.New("sdk_query_timeout: must be positive"))
	}
	if c.DataDir == "" || c.KeysDir == "" {
		errs = append(errs, errors.New("data_dir and keys_dir: must be set"))
	}
	if c.BotPortFirst < 1024 || c.BotPortLast > 65535 || c.BotPortFirst > c.BotPortLast {
		errs = append(errs, fmt.Errorf("bot ports: bad range %d-%d", c.BotPortFirst, c.BotPortLast))
	}
	switch c.WebhookPort {
	case 443, 80, 88, 8443:
	default:
		errs = append(errs, fmt.Errorf("webhook_port: Telegram accepts only 443, 80, 88 and 8443, got %d", c.WebhookPort))
	}
	l := c.Limits
	if l.Memory <= 0 || l.File <= 0 || l.FilesTotal <= 0 || l.OpenFiles <= 0 || l.Threads <= 0 {
		errs = append(errs, errors.New("limits: all limits must be positive"))
	}
	if c.PublicAddr != "" {
		if err := validHostName(c.PublicAddr); err != nil {
			errs = append(errs, fmt.Errorf("public_addr: %w", err))
		}
	}
	if c.Domain != "" {
		if err := validDomain(c.Domain); err != nil {
			errs = append(errs, fmt.Errorf("domain: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Validate checks panel settings.
func (c Panel) Validate() error {
	errs := []error{c.Common.validate(), validAddr("listen", c.Listen)}
	if c.CodexMCP {
		if err := validDomain(c.Domain); err != nil {
			errs = append(errs, fmt.Errorf("codex_mcp requires a web domain: %w", err))
		}
		_, port, err := net.SplitHostPort(c.WebListen)
		n, parseErr := strconv.ParseUint(port, 10, 16)
		if err != nil || parseErr != nil || n == 0 {
			errs = append(errs, errors.New("codex_mcp requires a valid web_listen port"))
		}
	}
	if c.Dev {
		errs = append(errs, validAddr("dev_addr", c.DevAddr))
	}
	if c.DataDir == "" {
		errs = append(errs, errors.New("data_dir: must be set"))
	}
	if c.PublicAddr != "" {
		if err := validHostName(c.PublicAddr); err != nil {
			errs = append(errs, fmt.Errorf("public_addr: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Print renders cfg as YAML. Configs hold no secrets, so nothing is hidden.
func Print(cfg any) string {
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return err.Error()
	}
	return string(b)
}
