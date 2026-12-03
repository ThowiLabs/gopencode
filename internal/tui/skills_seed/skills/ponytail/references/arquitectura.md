<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 22. Arquitectura

Preferir separación por responsabilidades reales:

- Controllers/handlers para entrada.
- Services para lógica de negocio.
- Repositories/store para persistencia.
- Middlewares para preocupaciones transversales.
- Config centralizada.
- Domain/models para entidades.
- Workers/queues si hay tareas largas.

Pero no crear capas vacías. Si una capa solo delega sin aportar valor, puede ser YAGNI.

La arquitectura debe ser tan simple como el proyecto permita y tan fuerte como el dominio requiera.

## Principios arquitectónicos

- **Dependency Inversion**: Las capas internas no dependen de las externas.
- **Separation of Concerns**: Cada módulo tiene una responsabilidad clara.
- **Loose Coupling**: Los módulos interactúan a través de contratos, no implementaciones.
- **High Cohesion**: El código relacionado vive junto.
- **Package by feature, not by layer**: Cuando el proyecto crece, agrupar por funcionalidad, no por tipo de archivo.

## Cuándo refactorizar arquitectura

- Cuando el mismo cambio requiere tocar más de 3 archivos no relacionados.
- Cuando una función crece más de 100 líneas.
- Cuando un paquete/módulo tiene más de 20 archivos.
- Cuando no puedes explicar la responsabilidad de un módulo en una frase.
- Cuando los tests son más difíciles de escribir que el código que prueban.

---
