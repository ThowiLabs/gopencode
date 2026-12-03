<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

## Bots

- Manejar sesiones y estados de conversación con claridad (state machine explícita).
- Permitir cancelar operaciones.
- Evitar estados colgados (timeouts en cada estado).
- Validar archivos, tamaños y permisos.
- No guardar archivos físicos más tiempo del necesario.
- Registrar auditoría útil.
- Manejar errores externos: APIs, Telegram, SMTP, red.
- Usar reintentos con backoff cuando aplique.
- Limitar concurrencia por usuario para evitar abusos.
- Sanitizar todo input del usuario antes de procesarlo.

---

## APIs

- Definir contratos claros (OpenAPI/Swagger).
- Validar payloads al entrar.
- Manejar errores consistentes (estructura estándar de error en JSON).
- Usar códigos HTTP correctos (no todo es 200 o 500).
- Documentar endpoints.
- Proteger autenticación y autorización.
- Rate limit si aplica (especialmente en endpoints públicos).
- Versionado de API si hay consumidores externos (`/api/v1/`).
- Validar content-type de requests.
- Paginación para colecciones grandes.
- Filtrado y ordenamiento como query parameters estandarizados.
- Idempotencia en operaciones POST/PUT cuando corresponda (idempotency keys).
- HATEOAS solo si los consumidores lo van a usar; no agregar por dogma.
- Límites de payload (body size limits en el server).
- Compresión de respuestas (gzip, brotli).

---

## Bases de datos

- Usar migraciones (nunca modificar esquema manualmente en producción).
- Índices donde correspondan (campos frecuentemente filtrados, foreign keys, campos de ordenamiento).
- Constraints para reglas críticas (NOT NULL, UNIQUE, CHECK, FOREIGN KEY).
- Transacciones para operaciones relacionadas.
- Backups si hay datos importantes (verificar que sean restaurables).
- Limpieza de datos temporales.
- Evitar guardar archivos binarios grandes en DB salvo razón fuerte.
- Queries parametrizados siempre (nunca concatenar strings para SQL).
- Connection pooling configurado.
- Monitorear slow queries.
- No usar SELECT * en producción; seleccionar campos necesarios.
- Soft delete con precaución: solo si hay requisito real de recuperación.
- Particionar tablas grandes cuando el volumen lo justifique.

---

## Herramientas CLI

- Usar flag parsing del lenguaje o librería estándar (`flag` en Go, `System.CommandLine` en .NET, `argparse` en Python, `commander` en Node.js).
- Documentar uso con `--help` completo y ejemplos.
- Códigos de salida correctos: 0 = éxito, 1+ = error.
- Output stderr para errores, stdout para resultados.
- Soporte para `--version`.
- Soporte para quiet mode (`--quiet` o `-q`) y verbose mode (`--verbose` o `-v`).
- Soporte para output en JSON (`--json`) cuando sea útil para piping.
- No asumir terminal interactivo: verificar si stdin/stdout es TTY antes de usar colores o prompts.
- Manejar SIGINT/SIGTERM gracefully.
- Progress bars solo si stdout es TTY.

---

## Desktop (Electron, Tauri, etc.)

- Preferir Tauri sobre Electron cuando sea viable (menor consumo de recursos).
- No dar acceso completo al filesystem sin necesidad.
- Sandboxear el renderer process.
- Validar IPC messages entre main y renderer.
- Firmar la aplicación para distribución.
- Auto-update con verificación de firma.
- Respetar convenciones de la plataforma (menú, atajos de teclado, ubicación de datos).
- Guardar datos de usuario en el directorio correcto del OS (AppData, Application Support, ~/.config).
- Manejar cierre limpio de la aplicación.

---

## Microservicios

- No crear microservicios sin una razón operacional real (escalado independiente, equipos independientes, tecnologías diferentes).
- Empezar con un monolito bien estructurado; extraer servicios cuando el dolor lo justifique.
- Cada servicio posee sus datos (no compartir base de datos entre servicios).
- Comunicación entre servicios: HTTP/gRPC para síncrono, mensajería (NATS, RabbitMQ, Kafka) para asíncrono.
- Circuit breakers para llamadas entre servicios.
- Retry con backoff exponencial y jitter.
- Timeouts en todas las llamadas entre servicios.
- Trazas distribuidas para debugging (OpenTelemetry).
- Health checks en cada servicio.
- Versionado de contratos entre servicios.
- Graceful shutdown: dejar de aceptar tráfico, terminar requests en vuelo, cerrar conexiones.
- No duplicar lógica de negocio entre servicios; si se necesita, extraer a librería compartida o crear un servicio dedicado.

---

## WebSockets

- Implementar heartbeat/ping-pong para detectar conexiones muertas.
- Manejar reconexión automática en el cliente con backoff.
- Autenticar la conexión WebSocket (token en el handshake, no en cada mensaje).
- Validar y sanitizar todos los mensajes recibidos.
- Limitar tamaño de mensajes.
- Limitar conexiones por usuario.
- Manejar desconexión limpia en ambos lados.
- No usar WebSocket si HTTP polling o SSE son suficientes.
- Buffering y backpressure cuando el cliente no consume mensajes lo suficientemente rápido.

---

## Colas y Workers

- Idempotencia: los workers deben poder procesar el mismo mensaje más de una vez sin efectos duplicados.
- Dead letter queue para mensajes que fallan repetidamente.
- Monitoreo de queue depth y processing time.
- Retry con backoff exponencial.
- Timeout por mensaje procesado.
- Graceful shutdown: terminar el mensaje actual antes de apagarse.
- Limitar concurrencia de workers.
- Logging con message ID para trazabilidad.
- No procesar mensajes que excedan el tamaño esperado sin validar.

---

## Caching

- Usar caché solo cuando haya un problema de rendimiento medible o una necesidad clara.
- Definir estrategia de invalidación antes de implementar el caché.
- Cache-aside (lazy loading) como patrón por defecto.
- TTL razonable según la frescura requerida de los datos.
- No cachear datos sensibles sin cifrado.
- Monitorear hit rate vs miss rate.
- Considerar cache stampede (thundering herd) en datos muy solicitados.
- No cachear errores salvo que sea intencional (negative caching con TTL corto).
- Documentar qué se cachea, dónde y por cuánto tiempo.

---
