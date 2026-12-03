---
name: ponytail-gain
description: >
  Muestra el ahorro medido de ponytail (código, costo, velocidad) del
  benchmark publicado. Display one-shot. Usar para /ponytail-gain, "¿qué
  ahorra ponytail?", "impacto ponytail".
license: MIT
---

# Ponytail Gain

Muestra este scoreboard cuando se invoque. One-shot: NO cambies el modo, no
escribas archivos de flags, no persistas nada.

Las cifras son el benchmark agéntico publicado de Ponytail 5: Claude Code
headless (Opus 5.5, esfuerzo default) en 39 tareas (tickets de features en un
repo real FastAPI + React, bug fixes, casos de seguridad y privacidad, apps
pequeñas), 5 corridas cada una, contra el mismo agente sin el skill. 18 de las
tareas tienen chequeos ocultos de corrección y seguridad. Cada cifra es la
media geométrica de las medianas por tarea. Son medidas, no calculadas desde
el repo actual. Fuente: `benchmarks/results/2026-10-07-agentic.md` y el README
de github.com/DietrichGebert/ponytail.

## Scoreboard

Renderiza barras ASCII planas. El largo de la barra muestra ponytail como
porción del baseline sin skill; la etiqueta lleva la cifra exacta:

```
  ponytail gain           benchmark · 39 tareas × 5 corridas · Opus 5.5

  sin skill       ████████████████████  100%
  Líneas de código █████████···········   47%   ▼ 53%
  Tokens de salida ███████████·········   55%   ▼ 45%
  Costo           ███████████████·····   74%   ▼ 26%
  Tiempo          ████████████········   59%   ▼ 41%
  Chequeos ocultos pasados        97%  (sin skill 96%)
  Tests donde la lógica los necesita  98%  (sin skill 68%)

  Este repo:  /ponytail-debt  (atajos que diferiste)
              /ponytail-audit (qué todavía se puede cortar)
```

## Límite de honestidad

Son promedios de benchmark, no este repo. NUNCA imprimas un número de ahorro
por repo ("ahorraste X líneas/tokens aquí"): la versión no construida nunca se
escribió, así que no hay baseline real del cual restar en un repo vivo. Las
únicas cifras reales por repo vienen de `/ponytail-debt` (un ledger contado),
y esta tarjeta apunta ahí en vez de inventar una.

## Límites

Display one-shot. No edita nada, no cambia el modo.
