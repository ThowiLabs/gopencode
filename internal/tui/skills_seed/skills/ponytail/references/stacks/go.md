<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

## Go

### Fundamentos
- Preferir binarios simples y estáticos cuando sea viable.
- Evitar CGO salvo necesidad real.
- Usar `context.Context` para cancelación y timeouts en toda operación que pueda bloquearse.
- Manejar SIGINT/SIGTERM con `signal.NotifyContext`.
- Usar `gofmt` (no negociable), `go vet`, `staticcheck` o `golangci-lint`.
- Mantener paquetes pequeños pero no fragmentar sin necesidad.
- Evitar interfaces prematuras. Definir interfaces en el paquete que las consume, no en el que las implementa.

### Errores
- Siempre verificar errores. `_ = err` está prohibido salvo justificación explícita con `deuda-tecnica:`.
- Envolver errores con contexto: `fmt.Errorf("operación X: %w", err)`.
- Usar `errors.Is()` y `errors.As()` para inspeccionar errores, no comparación de strings.
- Definir tipos de error del dominio con `errors.New()` o tipos custom cuando se necesite manejar de forma específica.
- No usar `panic` salvo en inicialización irrecuperable.

### Concurrencia
- Preferir channels para comunicación, mutex para protección de estado.
- Usar `sync.WaitGroup` para esperar múltiples goroutines.
- Usar `sync.Once` para inicialización lazy thread-safe.
- No lanzar goroutines sin mecanismo de terminación (context cancelable, done channel).
- Ejecutar `go test -race ./...` siempre para detectar data races.
- Usar `sync.Pool` solo después de medir que la alocación es un problema real.
- Preferir `sync.Map` sobre `map` + `sync.RWMutex` solo para cargas de trabajo con muchas lecturas y pocas escrituras en claves estables.

### HTTP
- Usar `http.Server` con timeouts configurados: `ReadTimeout`, `WriteTimeout`, `IdleTimeout`.
- No usar `http.DefaultServeMux` en producción (es global y mutable).
- Configurar `http.Client` con timeouts; nunca usar `http.DefaultClient` sin modificar.
- Cerrar `resp.Body` siempre con `defer resp.Body.Close()`.

### Base de datos
- Usar `database/sql` con prepared statements.
- Configurar `SetMaxOpenConns`, `SetMaxIdleConns`, `SetConnMaxLifetime`.
- Usar `sqlx` o `pgx` si se necesitan features adicionales pero no ORMs pesados salvo justificación.
- Manejar transacciones con `defer tx.Rollback()` y `tx.Commit()`.

### Testing
- Usar `testing.T` y subtests con `t.Run()`.
- Usar `testify` si las assertions nativas se vuelven verbosas (no obligatorio).
- Usar `httptest` para tests de handlers HTTP.
- Tests de integración con tag `//go:build integration`.
- Usar `t.Parallel()` cuando los tests no compartan estado.

### Build y deploy
- Compilar con `-ldflags="-s -w"` para reducir tamaño del binario.
- Cross-compile: `GOOS=linux GOARCH=amd64 go build`.
- Usar multi-stage Docker build:
```dockerfile
FROM golang:1.22-alpine AS builder
WORKDIR /app
COPY . .
RUN go build -o /bin/app ./cmd/app

FROM alpine:3.19
COPY --from=builder /bin/app /bin/app
ENTRYPOINT ["/bin/app"]
```

### Verificación antes de cerrar tarea
```bash
gofmt -w ./cmd ./internal
go vet ./...
go test ./...
go test -race ./...
govulncheck ./...
git diff --check
```

---
