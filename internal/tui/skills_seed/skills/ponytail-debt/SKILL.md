---
name: ponytail-debt
description: >
  Lista cada comentario `deuda-tecnica:` (y los `shortcut:` / `ponytail:` del
  upstream) como un ledger de deuda. Reporte one-shot, no cambia nada. Usar
  para "deuda ponytail", "¿qué difirió ponytail?", "lista los atajos",
  /ponytail-debt.
license: MIT
---

# Ponytail Debt

Cada simplificación deliberada se marca con un comentario que nombra su
límite y cuándo mejorar. En esta metodología el marcador principal es
`deuda-tecnica:`; el upstream usa `shortcut:` (y código viejo, `ponytail:`).
Este skill los cosecha todos en un solo ledger para que un "después" no se
vuelva "nunca" en silencio.

Convención: `deuda-tecnica: <límite>, <cuándo mejorar>`
Ejemplo: `// deuda-tecnica: mutex global, cambiar a locks por cuenta si hay concurrencia alta.`

## Escaneo

Busca los marcadores en comentarios, saltando `.git` y todo lo que los
`.gitignore` ignoren (dependencias, build output, caches, en cualquier stack):

```bash
git grep --no-index --exclude-standard -nE '(#|//|/[*]) ?(deuda-tecnica|shortcut|ponytail):'
```

(agrega otros prefijos de comentario si tu stack los usa). Carpetas típicas a
ignorar si no hay `.gitignore`: `node_modules/`, `vendor/`, `dist/`, `build/`,
`coverage/`, `bin/`, `obj/`, `.gradle/`, `.idea/`.

Si el usuario nombra su propia palabra marcadora (`/ponytail-debt TODO`),
busca esa palabra en su lugar.

Cada hit es una fila del ledger. El prefijo de comentario deja fuera la prosa
que solo menciona la convención. Salta los hits que no son un diferimiento
(por ejemplo, una nota sobre un atajo de teclado).

## Salida

Una fila por marcador, agrupado por archivo:

`<archivo>:<línea> — <qué se simplificó>. límite: <el límite nombrado>. mejora: <el trigger para revisarlo>.`

La convención es `deuda-tecnica: <límite>, <cuándo mejorar>`, así que el
límite y el trigger salen directo del comentario. ¿Quieres un dueño por fila?
Agrega `git blame -L<línea>,<línea>`.

Marca el riesgo de pudrición: todo marcador que no nombre camino de mejora ni
trigger lleva la etiqueta `no-trigger`; esos son los que se pudren en silencio.

Termina con `<N> marcadores, <M> sin trigger.` Nada encontrado:
`Sin deuda de atajos. Ledger limpio.`

## Límites

Lee y reporta, no cambia nada. Para persistirlo, pide confirmación y escribe
el ledger en un archivo (ej. `PONYTAIL-DEBT.md`). One-shot.

> Adaptado de Ponytail v5.3.3 (Dietrich Gebert, MIT); marcador principal
> `deuda-tecnica:` según la metodología del usuario, compatible con
> `shortcut:` y `ponytail:`.
