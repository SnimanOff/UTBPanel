//go:build codex_e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SnimanOff/UTBPanel/backend/internal/api"
	"github.com/SnimanOff/UTBPanel/backend/internal/bots"
	"github.com/SnimanOff/UTBPanel/backend/internal/mcp"
	"github.com/SnimanOff/UTBPanel/backend/internal/store"
	"github.com/SnimanOff/UTBPanel/backend/internal/store/migrations"
	"github.com/SnimanOff/UTBPanel/backend/internal/webaccess"
)

// TestCodexNativeLogin exercises the actual CLI app-server and a browser
// with an ephemeral virtual authenticator. No user account, existing browser
// profile, machine trust-store change, production data or model call.
func TestCodexNativeLogin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	dist, err := filepath.Abs("../../frontend/dist")
	must(err)
	_, err = os.Stat(filepath.Join(dist, "index.html"))
	must(err)
	db, err := store.Open(ctx, filepath.Join(root, "test.db"), migrations.Panel())
	must(err)
	defer db.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := api.New(nil, nil, log)
	a.Mux.HandleFunc("GET /api/bots", func(w http.ResponseWriter, _ *http.Request) { api.WriteJSON(w, 200, []any{}) })
	service, err := mcp.New(a.Mux, nil, log)
	must(err)
	service.Groups = &bots.Groups{DB: db}
	service.DB = db
	var web http.Handler
	var exchanges atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth/") || strings.HasPrefix(r.URL.Path, "/.well-known/") || r.URL.Path == "/codex/mcp" {
			t.Logf("local %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Path == "/oauth/token" {
			out := httptest.NewRecorder()
			web.ServeHTTP(out, r)
			if out.Code == 200 && exchanges.Add(1) == 1 {
				// Shorten the first synthetic token only. The client must use the
				// refresh flow before it can list tools.
				var reply map[string]any
				if err := json.Unmarshal(out.Body.Bytes(), &reply); err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				if _, err := db.W.Exec("UPDATE web_mcp_grants SET access_until=unixepoch()+1"); err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				reply["expires_in"] = 1
				api.WriteJSON(w, 200, reply)
				return
			}
			for key, values := range out.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(out.Code)
			_, _ = w.Write(out.Body.Bytes())
			return
		}
		web.ServeHTTP(w, r)
	}))
	st := &webaccess.Store{DB: db}
	listener, err := webaccess.New(st, "localhost", srv.Listener.Addr().String(), a, api.Static(dist), log)
	must(err)
	listener.EnableCodex(service)
	service.RecheckGrant = listener.RecheckGrant
	web = listener.Handler()
	// A single, temporary loopback certificate trusted only in test processes.
	certKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &certKey.PublicKey, certKey)
	must(err)
	path := filepath.Join(root, "test.pem")
	must(os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	pub, err := x509.MarshalPKIXPublicKey(&certKey.PublicKey)
	must(err)
	pin := sha256.Sum256(pub)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: certKey}}}
	srv.StartTLS()
	defer srv.Close()

	user, invite, err := st.Create(ctx, webaccess.Access{Name: "Fixture", Role: webaccess.RoleManage, Bots: []int64{22}})
	must(err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	must(err)
	fixture, err := x509.MarshalPKCS8PrivateKey(key)
	must(err)
	id := make([]byte, 32)
	_, err = rand.Read(id)
	must(err)
	_, err = st.Enroll(ctx, invite, user.ID, webaccess.Credential{ID: id, PublicKey: public, Alg: -7}, "test", "virtual", "")
	must(err)
	must(st.Approve(ctx, id))

	for _, dir := range []string{"codex", "tmp", "profile", "local", "roaming"} {
		must(os.Mkdir(filepath.Join(root, dir), 0700))
	}
	snippet, err := os.ReadFile("../../docs/codex.toml")
	must(err)
	if strings.Count(string(snippet), "https://panel.example:9443/codex/mcp") != 1 {
		t.Fatal("expected one example endpoint")
	}
	config := `mcp_oauth_credentials_store = "file"
check_for_update_on_startup = false
[analytics]
enabled = false
` + strings.Replace(string(snippet), "https://panel.example:9443", listener.RP.Origin, 1)
	must(os.WriteFile(filepath.Join(root, "codex", "config.toml"), []byte(config), 0600))
	input, err := json.Marshal(map[string]any{"origin": listener.RP.Origin, "pin": base64.StdEncoding.EncodeToString(pin[:]), "credential": id, "fixture": fixture})
	must(err)
	codex, err := exec.LookPath("codex")
	must(err)
	script, err := filepath.Abs("codex_browser.mjs")
	must(err)
	cmd := exec.CommandContext(ctx, "node", script)
	cmd.Dir = root
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	for _, k := range []string{"PATH", "SystemRoot", "SystemDrive", "WINDIR", "PATHEXT", "ComSpec", "ProgramFiles", "ProgramFiles(x86)", "ProgramData", "CommonProgramFiles", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS", "UTBP_BROWSER", "UTBP_PLAYWRIGHT", "UTBP_SCREENSHOTS"} {
		if v := os.Getenv(k); v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	for k, v := range map[string]string{
		"CODEX_HOME": "codex", "TMP": "tmp", "TEMP": "tmp", "TMPDIR": "tmp", "USERPROFILE": "profile", "HOME": "profile", "LOCALAPPDATA": "local", "APPDATA": "roaming",
	} {
		cmd.Env = append(cmd.Env, k+"="+filepath.Join(root, v))
	}
	cmd.Env = append(cmd.Env, "UTBP_CLI="+codex, "CODEX_CA_CERTIFICATE="+path, "SSL_CERT_FILE="+path,
		"NO_PROXY=localhost,127.0.0.1,::1", "HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9")
	must(cmd.Run())
	if exchanges.Load() < 2 {
		t.Fatal("the native client did not refresh")
	}
	var count int
	must(db.R.QueryRowContext(ctx, "SELECT COUNT(*) FROM web_mcp_grants").Scan(&count))
	if count != 0 {
		t.Fatal("grant still active after revocation")
	}
}
