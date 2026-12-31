# Проверка прямого подключения Codex

Стенд запускает UTBPanel на временном порту loopback с собственной базой SQLite. Для сквозного прогона используются реальный локальный Codex app-server, Chromium и виртуальный ключ WebAuthn. У тестовых профилей нет доступа к рабочим учётным данным. Все операции управления в тестах выполняются над имитациями ботов.

## Воспроизведение

В каталоге `backend` выполните `go test ./...` и `go vet ./...`. В `frontend` установите зависимости по lock-файлу, запустите `npm run check` и `npm run build`.

Для отдельного сквозного теста нужны команды `node`, `codex`, установленный `playwright-core` и совместимый Chromium. Укажите в `UTBP_PLAYWRIGHT` путь к модулю, в `UTBP_BROWSER` путь к исполняемому файлу браузера. По желанию укажите в `UTBP_SCREENSHOTS` пустой каталог для снимков с тестовыми данными. Из `backend` выполните

```sh
go test -count=1 -tags=codex_e2e -run '^TestCodexNativeLogin$' -v ./e2e
```

Тест использует [публикуемую конфигурацию](codex.toml), заменив только демонстрационный адрес. В процессе проверки клиент получает временный сертификат стенда. Системное хранилище сертификатов не меняется. Первый токен доступа имеет искусственно короткий срок действия для проверки обновления без долгого ожидания.

## Какие сценарии проверены

| Проверка | Исходное поведение | Проверенное поведение |
| --- | --- | --- |
| `TestWebScopeAndGroupIntersection` | Проверялась только группа, в том числе для роли просмотра | Для вызова одновременно нужны разрешённый бот, роль и режим группы |
| `TestWebScopeFiltersListsAndTrials` | Общий ответ, пробный прогон и ping выдавали лишние данные | Скрыты недоступные боты и связанная информация |
| `TestWebCatalogByRole` | Всем выдавался каталог устройства | Наборы инструментов различаются, общие административные операции исключены |
| `TestWebApprovalRequiresLiveGrant` | Отложенная остановка исполнялась без проверки веб-разрешения | При отсутствии проверяющего сервиса действие не выполнено |
| `TestWebCommandRechecksAfterQueue` | Команда после ожидания использовала права на момент входа | Отзыв, понижение роли, исключение бота и отключение проверки останавливают команду до вызова API |
| `TestWebWaitCannotOutliveScope` | Результат оставался доступным после потери прав | Ожидание учитывает актуальные права и режим группы |
| `TestCodexMCPExplicitOptIn` | Конфигурация игнорировала флаг | По умолчанию выключено, для включения нужны домен и корректный порт |
| `TestCodexDiscoveryAndTransportBoundary` | Веб-сервер возвращал SPA или блокировал протокол через CSRF | Доступны метаданные, защищённый маршрут требует подходящий bearer и HTTPS |
| `TestCodexLoopbackRegistrationAndPKCE` | Регистрация возвращала 403 | Проверены локальный адрес возврата, привязка клиента, ресурса и S256 |
| `TestCodexPasskeyGrantLifecycle` | Регистрации клиента не было | WebAuthn, ограничение прав, разделение cookie и bearer, отзыв |
| `TestCodexCodeBindingAndReplay` | Вход прерывался до обмена кода | Неверные параметры отклонены, повтор кода аннулирует разрешение |
| `TestCodexRefreshRotationAndRevocation` | Токены не выдавались | Обновление меняет пару, повторное применение старого токена аннулирует разрешение |
| `TestCodexPasskeyAndExpiry` | Отсутствовал вход | Неверная подпись, чужой запрос, неодобренный или отозванный ключ и истёкший доступ отклоняются |
| `TestPanelCodexWiring` | Флаг не подключал проверку разрешений | Используются та же служба MCP, группы и аудит, повторная проверка подключена только при включении |
| `TestCodexNativeLogin` | Не было экрана согласия и ссылки управления, затем уточнены подсказки | Клиент обнаруживает сервер, отменяет и повторяет вход, обновляет токен, получает каталог и теряет доступ после отзыва. Проверены узкий и широкий экраны |

Дополнительные проверки после реализации прошли с первого запуска. `TestWebOwnerRechecksCurrentRoleAndBot` проверяет шесть исходов решения владельца. `TestWebSDKCommandsUnderPolicy` проверяет перезапуск, подтверждение и ограничения после смены группы по протоколу. `TestCodexSessionIsolationAndCleanup` проверяет изоляцию аккаунтов, отзыв OAuth и очистку. `TestCodexConcurrentRefresh` проверяет два одновременных обновления.

До и после изменения проходили `TestWebListenerKeepsPrivateRoutesClosed`, `TestPendingActions`, `TestDirectUploadWithMCPToken`, `TestLevelsInEveryMode`, `TestPrivilegeEscalation`, `TestConfirmedConfigConflict`, `TestMCPGroupPolicyChecksCurrentScopeAndFiltersGlobalLists`, `TestMCPModesAreOwnerUIOnly`, `TestSecretsThroughMCP`, `TestStreamableToolsValidateInputsBindDevicesAndAuditReads`, `TestUntrustedFieldsAreWrapped`, `TestGeneratedCodeIsFresh`, `TestEveryOperationHasMCPLevel` и `TestRoutesMatchSpec`.

Локальный прогон не проверяет доступность конкретного сервера, его сертификат, версию установленной панели или выданные в ней права.
