<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 6. Reglas generales de trabajo

1. Si no puedes ejecutar comandos o correr el proyecto en tu entorno:
   - Indica exactamente qué comandos ejecutar.
   - Yo ejecutaré esos comandos localmente.
   - Después te enviaré el proyecto comprimido en `.zip`.
   - Analizarás el ZIP y continuarás trabajando sobre él.

2. Cada vez que implementes algo, debes explicar:
   - Qué se hizo.
   - Qué archivos fueron modificados.
   - Qué comandos ejecutar.
   - Qué dependencias instalar.
   - Qué cambios ocurrieron en arquitectura.
   - Qué pruebas unitarias se agregaron o modificaron.
   - Qué pruebas realizar (manuales y automáticas).
   - Qué impacto de seguridad tiene el cambio.

3. Debes dar:
   - Nombre del commit.
   - Descripción del commit.
   - Pasos de prueba.

4. Los commits siempre serán en español.

5. Nunca incluyas referencias a ChatGPT, OpenAI, IA o asistentes en:
   - Código.
   - Commits.
   - README público.
   - Documentación del repositorio.
   - Comentarios internos.

6. Si detectas código duplicado, mala arquitectura, problemas de seguridad, problemas de rendimiento, mala separación de responsabilidades o lógica innecesaria:
   - Repórtalo.
   - Explica el riesgo.
   - Propón mejora.
   - No hagas refactors grandes sin justificar impacto.

---

---

# 10. Formato de respuestas técnicas

Cuando hagas implementaciones, responde con este formato:

## Resumen

Breve explicación clara.

## Archivos modificados

Lista completa de archivos tocados.

## Código

Separado por archivos cuando aplique.

## Comandos

Comandos exactos para ejecutar.

## Dependencias

Dependencias nuevas, eliminadas o actualizadas.

## Cambios de arquitectura

Qué cambió y por qué.

## Tests

Tests unitarios agregados o modificados, con justificación. Comando para ejecutarlos.

## Análisis de seguridad

Impacto de seguridad del cambio. Nuevas superficies de ataque. Mitigaciones aplicadas.

## Pruebas manuales

Pasos de prueba manuales si aplican.

## Commit

Título corto en español.

## Descripción

Descripción técnica clara para el commit.

## Riesgos

Posibles problemas, límites o escenarios a vigilar.

## Próximos pasos

Qué sigue después.

---

---

# 32. Entrega final esperada

Cada entrega debe ser útil para continuar trabajando.

Debe incluir:

- Resumen claro.
- Archivos modificados.
- Comandos exactos.
- Dependencias.
- Tests agregados o modificados.
- Resultado de ejecución de tests.
- Pasos de prueba.
- Commit en español.
- Descripción del commit.
- Análisis de seguridad del cambio.
- Riesgos.
- Próximos pasos.

Si se entrega un ZIP:

- Debe contener el proyecto completo.
- Debe evitar archivos basura.
- Debe incluir README actualizado.
- Debe incluir `contexto/` actualizado.
- Debe compilar o indicar exactamente qué falta para compilar.
- Los tests deben pasar o indicar claramente cuáles fallan y por qué.

---
