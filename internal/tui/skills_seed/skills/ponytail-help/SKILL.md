---
name: ponytail-help
description: >
  Referencia rápida de niveles, skills y comandos ponytail. Display one-shot.
  Usar para /ponytail-help, "ayuda ponytail", "¿cómo uso ponytail?".
license: MIT
---

# Ponytail Help

Muestra esta tarjeta de referencia cuando se invoque. One-shot: NO cambies el
modo, no escribas archivos de flags, no persistas nada.

## Niveles

| Nivel | Trigger | Qué cambia |
|-------|---------|------------|
| **Lite** | `/ponytail lite` | Construye lo pedido, nombra la opción más pequeña en una línea. |
| **Full** | `/ponytail` | El cambio completo más pequeño, un chequeo donde la lógica lo necesita, y una respuesta que nombra lo saltado y cualquier riesgo. Default. |
| **Ultra** | `/ponytail ultra` | Además cuestiona el pedido y empuja antes de construir. |

El nivel se mantiene hasta cambiarlo o terminar la sesión.

## Skills

| Skill | Trigger | Qué hace |
|-------|---------|----------|
| **ponytail** | `/ponytail` | El modo perezoso: menor código nuevo, respuestas claras que nombran lo saltado y los riesgos. Referencias bajo demanda (seguridad, tests, stacks…). |
| **ponytail-workflow** | (al iniciar proyecto / recibir ZIP / entregar) | Flujo persistente: `contexto/`, `tareas/`, Git en español, formato de entrega formal. |
| **ponytail-review** | `/ponytail-review` | Revisión de calidad de un diff: bugs, seguridad, carga, tests faltantes, velocidad, qué cortar. |
| **ponytail-audit** | `/ponytail-audit` | La misma revisión de calidad para todo el repo, ordenada. |
| **ponytail-debt** | `/ponytail-debt` | Cosecha comentarios `deuda-tecnica:` / `shortcut:` en un ledger rastreado. |
| **ponytail-gain** | `/ponytail-gain` | Scoreboard de impacto medido: menos código, menos costo, más velocidad. |
| **ponytail-help** | `/ponytail-help` | Esta tarjeta. |

En Codex CLI y la extensión IDE, invoca los skills con `$ponytail:ponytail`,
`$ponytail:ponytail-review`, etc. Claude Code y OpenCode usan las formas slash.

## Desactivar

Di "stop ponytail" o "modo normal". Retoma cuando quieras con `/ponytail`.
`/ponytail off` también funciona.

## Configurar modo default

Modo default = `full`, activo automáticamente en cada sesión. Cambiarlo:

**Variable de entorno** (prioridad más alta):
```bash
export PONYTAIL_DEFAULT_MODE=ultra
```

**Archivo de config** (`~/.config/ponytail/config.json`, Windows: `%APPDATA%\ponytail\config.json`):
```json
{ "defaultMode": "lite" }
```

`"off"` desactiva la auto-activación al inicio de sesión; actívalo a mano con
`/ponytail` cuando lo quieras. Resolución: env var > config > `full`.

## Más

Upstream: https://github.com/DietrichGebert/ponytail (MIT). Esta versión
(`ponytail-pro`) extiende el núcleo con la metodología del usuario: seguridad
continua, tests obligatorios, reglas por stack y flujo persistente
(`contexto/` + `tareas/` + Git en español).
