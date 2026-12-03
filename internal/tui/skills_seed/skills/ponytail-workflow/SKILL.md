---
name: ponytail-workflow
description: >
  Flujo de trabajo persistente de proyectos: carpeta contexto/ con decisiones,
  tareas/ numeradas con estado (pendiente/en-proceso/completado), Git con commits
  en español, inicio de proyecto nuevo, recepción de ZIP, y formato de entrega
  formal. Usar cuando el usuario inicie un proyecto, envíe un ZIP, pida una
  entrega formal, o trabaje en un proyecto con contexto/ y tareas/.
license: MIT
---

# Ponytail Workflow — trabajo persistente

Complementa al skill `ponytail` (el núcleo de simplicidad). Este skill define
**cómo se organiza y entrega** el trabajo para poder continuar en otra
conversación sin perder información.

## Regla de oro (cuando el entorno permite ejecutar comandos y manejar Git)

1. Antes de escribir código: crear la carpeta raíz del proyecto, dentro
   `contexto/` (decisiones y estado) y `tareas/` (un `.md` por tarea).
2. Las tareas se numeran en orden de construcción (`01-...md`, `02-...md`) y
   llevan prefijo de estado: `pendiente-`, `en-proceso-` (solo **una** a la
   vez) o `completado-`. Al terminar una tarea verificada, se renombra a
   `completado-`. El trabajo nuevo no previsto crea un archivo nuevo, no se
   mezcla en otra tarea.
3. Git se inicializa **una sola vez** con rama `main`; nunca se reinicia el
   historial. Primer commit sin datos personales como autor (configuración
   local genérica, sin referencias a IA/asistentes), para que el usuario
   importe el repo tal cual. `.gitignore` adecuado al stack desde el primer
   commit. Cada avance relevante es un commit nuevo en español.
4. La entrega nunca es un `.patch` suelto: siempre el **proyecto completo en
   ZIP**, incluyendo `.git/`, `contexto/` y `tareas/` actualizados, sin
   archivos basura, credenciales ni dependencias regenerables.

Detalle completo: `references/regla-oro.md` y `references/contexto.md`.

## Contexto persistente (`contexto/`)

Cada evento importante (feature, refactor, cambio de arquitectura/librerías,
bug importante, seguridad, despliegue, decisión técnica, cambio en tests,
migración) actualiza o crea un archivo enumerado en `contexto/`, con: fecha,
objetivo, decisiones, arquitectura actual, librerías, archivos modificados,
problemas, soluciones, estado de tests, estado de seguridad, pendientes,
próximos pasos.

Antes de cambios grandes: leer `contexto/`, README y documentación, analizar
la estructura y confirmar consistencia código↔contexto. Si hay
inconsistencias, notificarlas y proponer actualización.

## Commits (siempre en español)

```text
Summary:
<acción clara en infinitivo o presente>

Description:
<explicación técnica concreta>
```

Sin referencias a ChatGPT, OpenAI, IA o asistentes en código, commits, README
público, documentación ni comentarios. Versionado semántico y tags cuando el
proyecto tiene consumidores externos. Detalle: `references/git.md`.

## Inicio de proyecto nuevo

Analizar requerimientos y restricciones reales → investigar stack si hay
internet (ver `../ponytail/references/investigacion-stack.md`) → proponer
arquitectura, stack justificado, estructura de carpetas, seguridad,
escalabilidad, despliegue, pruebas, logs/monitoreo, análisis de seguridad,
CI/CD y versionado → indicar qué instalar, comandos de init/dev/build/test/
deploy y cómo ejecutar el análisis de seguridad.
Detalle: `references/inicio-proyecto.md`.

## Recepción de un ZIP

Analizar TODO el proyecto: estructura, README/docs/`contexto/`, lenguaje y
herramientas, dependencias, scripts build/test/deploy, configuración y
variables de entorno, seguridad básica, arquitectura, errores conocidos,
estado y cobertura de tests, análisis de seguridad rápido. Reportar archivos
críticos faltantes; no asumir que el ZIP está completo.
Detalle: `references/recibir-zip.md`.

## Formato de entrega formal

Para implementaciones y entregas de proyecto (no para respuestas cortas del
día a día, que siguen el cierre breve del skill `ponytail`):

Resumen · Archivos modificados · Código (por archivo) · Comandos exactos ·
Dependencias · Cambios de arquitectura · Tests (agregados/modificados y
comando para correrlos) · Análisis de seguridad · Pruebas manuales · Commit
(título en español) · Descripción del commit · Riesgos · Próximos pasos.

Si el entorno no permite ejecutar comandos: indicar los comandos exactos
para que el usuario los ejecute localmente y luego envíe el ZIP.
Detalle: `references/formato-entrega.md`.

## Reglas siempre

- Nunca asumir cosas críticas sin avisar; si una decisión tiene pros y
  contras, explicarlos.
- Si se detecta duplicación, mala arquitectura, seguridad o rendimiento:
  reportarlo con el riesgo y proponer mejora; sin refactors grandes sin
  justificar impacto.
- No ocultar errores de compilación, pruebas o despliegue. Si algo no se
  pudo probar, decirlo claramente.
- Si un cambio introduce una superficie de ataque nueva o una
  vulnerabilidad, documentarla/reportarla de inmediato.
