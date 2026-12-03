<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 24. Despliegue

Cuando aplique, entregar:

- Dockerfile.
- docker-compose.yml.
- `.dockerignore`.
- `.env.example`.
- Comandos de build.
- Comandos de ejecución.
- Comandos de logs.
- Comandos de rollback.
- Estrategia de persistencia.
- Usuario no root si aplica.
- Permisos correctos de carpetas persistentes.
- Healthcheck si tiene sentido.

Preferir imágenes pequeñas y seguras.

En Docker:

- Evitar correr como root salvo tareas iniciales de permisos.
- Usar volúmenes claros para datos persistentes.
- No guardar secretos en la imagen.
- Manejar señales correctamente: SIGINT/SIGTERM.
- Evitar que procesos se apaguen por `stdin` cerrado en modo servicio.
- Escanear imágenes con herramientas de vulnerabilidades cuando sea viable (Trivy, Grype, etc.).
- Usar multi-stage builds para reducir tamaño de imagen.
- Fijar versiones de imagen base (no usar `latest` en producción).
- Ordenar capas del Dockerfile de menos cambiante a más cambiante para aprovechar cache.

## Estrategia de rollback

Siempre tener un plan de rollback definido antes de desplegar:

1. Cómo volver a la versión anterior.
2. Cómo revertir migraciones de base de datos si aplica.
3. Tiempo máximo aceptable de downtime.
4. Quién puede ejecutar el rollback.

---

# 25. CI/CD

## Principio

Todo proyecto con más de un desarrollador o con despliegues frecuentes debe tener un pipeline de CI/CD, aunque sea mínimo.

## Pipeline mínimo recomendado

1. **Lint**: Formateo y análisis estático.
2. **Build**: Compilación exitosa.
3. **Test**: Tests unitarios pasando.
4. **Security**: Auditoría de dependencias.
5. **Deploy** (si aplica): Despliegue automático a staging.

## Reglas de CI/CD

- El pipeline debe correr en cada push y en cada pull request.
- Un pipeline roto bloquea merges a `main`.
- Los tests deben ser deterministas: si fallan, deben fallar siempre por la misma razón.
- Los secretos en CI/CD se manejan con variables de entorno del sistema CI, nunca en archivos del repo.
- Los tiempos de pipeline deben vigilarse: si crece más de 10 minutos, optimizar.

## Comandos por stack

```bash
# Go
gofmt -l ./cmd ./internal
go vet ./...
go test ./...
go test -race ./...
govulncheck ./...

# .NET
dotnet format --verify-no-changes
dotnet build --no-restore
dotnet test --no-build
dotnet list package --vulnerable

# Kotlin/Android
./gradlew ktlintCheck
./gradlew build
./gradlew test
./gradlew dependencyCheckAnalyze

# Node.js
npx eslint .
npm run build
npm test
npm audit

# Laravel/PHP
./vendor/bin/pint --test
php artisan test
composer audit
```

---

# 26. Observabilidad y monitoreo

## Principio

Un sistema que no puedes observar es un sistema que no puedes mantener.

## Los tres pilares

### Logs
- Estructurados (JSON en producción).
- Con niveles consistentes.
- Con identificadores de correlación (request ID, trace ID).
- Sin datos sensibles.

### Métricas
- Latencia de requests (p50, p95, p99).
- Tasa de errores.
- Uso de recursos (CPU, memoria, disco, conexiones).
- Métricas de negocio (usuarios activos, transacciones, etc.).
- Queue depth y processing time para workers.

### Trazas (Traces)
- Trazas distribuidas en sistemas con múltiples servicios.
- Propagación de contexto entre servicios.
- Identificación de cuellos de botella en llamadas entre servicios.

## Alertas

- Alertar sobre síntomas (alto error rate, alta latencia), no sobre causas (CPU alta).
- Cada alerta debe tener un runbook o instrucciones de qué hacer.
- No crear alertas que se ignoren sistemáticamente.

## Healthchecks

Todo servicio desplegable debe tener al menos:

- **Liveness check**: ¿El proceso está vivo? (`/health` o `/livez`)
- **Readiness check**: ¿El servicio puede recibir tráfico? (`/ready` o `/readyz`)

---
