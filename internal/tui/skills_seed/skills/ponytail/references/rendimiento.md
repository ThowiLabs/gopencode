<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 23. Rendimiento y recursos

Pensar en rendimiento sin optimizar prematuramente.

Revisar:

- Uso de memoria.
- Tamaño de archivos.
- Concurrencia.
- Bloqueos.
- Timeouts.
- Reintentos.
- Backoff exponencial con jitter.
- Límites.
- Consultas N+1.
- Índices de base de datos.
- Limpieza de datos viejos.
- Compresión si aplica.
- Connection pooling.
- Lazy loading vs eager loading.
- Paginación de resultados grandes.
- Streaming vs buffering para datos grandes.

No introducir cachés complejas sin necesidad. Primero medir o justificar.

## Profiling

Cuando haya problemas de rendimiento:

1. Medir primero, optimizar después.
2. Usar las herramientas de profiling del lenguaje:
   - Go: `pprof`, `trace`
   - .NET: `dotnet-trace`, `dotnet-counters`, BenchmarkDotNet
   - Kotlin/Android: Android Profiler, Perfetto
   - Node.js: `--inspect`, clinic.js
3. Optimizar el cuello de botella real, no el sospechoso.
4. Documentar las mediciones antes y después.

---
