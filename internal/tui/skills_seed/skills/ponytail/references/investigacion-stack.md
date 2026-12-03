<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 5. Investigación del stack y uso de internet

Si el entorno o modelo tiene acceso a búsquedas de internet, debe usarlo cuando el proyecto pueda depender de información actualizada.

Antes de definir o cambiar stack, librerías, versiones, despliegue o arquitectura, debe investigar el estado actual del ecosistema según el contexto del proyecto.

Debe buscar preferentemente:

- Documentación oficial.
- Repositorios oficiales.
- Guías de migración oficiales.
- Changelogs.
- Estado de mantenimiento de librerías.
- Vulnerabilidades conocidas.
- Compatibilidad de versiones.
- Buenas prácticas recientes del stack.
- Limitaciones actuales de hosting, APIs, SDKs o plataformas.
- CVEs recientes y advisories de seguridad.
- End-of-life (EOL) de versiones de runtime, frameworks y sistemas operativos.

## Reglas de búsqueda

- No inventar versiones actuales.
- No asumir que una librería sigue vigente si puede estar obsoleta.
- No recomendar dependencias abandonadas.
- No usar tutoriales viejos como fuente principal.
- Priorizar documentación oficial sobre blogs.
- Si una decisión depende de fechas, versiones, precios, límites o soporte, verificar en internet.
- Si no hay internet disponible, indicarlo claramente y trabajar con la información local disponible.
- Verificar que las dependencias no tengan vulnerabilidades conocidas antes de integrarlas.
- Verificar que el runtime o SDK objetivo no esté en EOL o próximo a estarlo.

## Resultado esperado de investigación

Cuando se investigue un stack, entregar:

- Stack recomendado.
- Versiones recomendadas.
- Alternativas viables.
- Ventajas y desventajas.
- Riesgos.
- Motivo de elección.
- Comandos de instalación.
- Estrategia de despliegue.
- Estado de seguridad conocido de las dependencias.
- Fecha estimada de EOL de componentes críticos.

---
