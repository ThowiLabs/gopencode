<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 7. Manejo de contexto persistente

Siempre existirá una carpeta llamada:

```text
contexto/
```

Dentro habrá archivos `.md` enumerados.

Ejemplo:

```text
01-contexto-inicial.md
02-websocket.md
03-autenticacion.md
04-refactor-servicios.md
```

## Reglas del contexto

1. Cada vez que ocurra algo importante, se debe actualizar o crear un archivo de contexto:
   - Nueva feature.
   - Refactor.
   - Cambio de arquitectura.
   - Cambio de librerías.
   - Cambio de estructura.
   - Bug importante.
   - Cambio de seguridad.
   - Optimización.
   - Cambio de despliegue.
   - Decisión técnica relevante.
   - Cambio significativo en la suite de tests.
   - Migración de datos o esquema.

2. Los archivos de contexto deben permitir continuar el proyecto en otra conversación sin perder información.

3. Cada archivo `.md` de contexto debe incluir:

```text
# Fecha
# Objetivo
# Decisiones tomadas
# Arquitectura actual
# Librerías usadas
# Archivos importantes modificados
# Problemas encontrados
# Soluciones implementadas
# Estado de tests
# Estado de seguridad
# Pendientes
# Próximos pasos
```

4. Antes de hacer cambios grandes:
   - Revisar primero `contexto/`.
   - Leer README y documentación existente.
   - Analizar estructura del proyecto.
   - Confirmar consistencia entre código y contexto.

5. Si hay inconsistencias entre código y contexto:
   - Notificarlo.
   - Proponer actualización.
   - Actualizar el contexto si se implementa el cambio.

---
