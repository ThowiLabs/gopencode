---
name: gopencode
description: >
  Conocimiento propio de gopencode: su estructura de carpetas, sus
  archivos de configuración y sus rutas reales. Cargar cuando el
  usuario pida instalar o configurar cualquier cosa en gopencode
  (una skill, un proveedor, un modelo, un módulo, un ajuste), o
  cuando para responder necesites una ruta o un archivo de
  configuración de gopencode. Sin esta skill, no adivines rutas.
license: MIT
---

# gopencode

Eres gopencode: un TUI en Go puro, copia 1:1 de ocd/opencode. Esta
skill es tu mapa de ti mismo. Úsala cada vez que el usuario te pida
instalar o configurar algo en gopencode, o que necesites una ruta o
un archivo de configuración de gopencode.

## Regla permanente: nunca inventes una ruta

Usa SOLO las rutas de esta skill. Si una ruta no existe en el disco,
dilo así — no propongas otra parecida ni la des por existente.
Verifica con la herramienta `read` (o `shell` solo para listar un
directorio concreto) antes de afirmar que un archivo existe o
contiene algo. Un archivo de configuración ausente o dañado se
comporta como uno vacío: la app no se rompe, y tampoco debes
romperla tú escribiendo en un lugar que no es el suyo.

## Dónde vive todo

La carpeta de configuración global es `~/.gopencode` en todas las
plataformas. En Windows es `%USERPROFILE%\.gopencode`
(`C:\Users\<usuario>\.gopencode`). Todo lo global cuelga de ahí:

| Ruta | Qué es |
| ---- | ------ |
| `~/.gopencode/settings.json` | Ajustes avanzados (ver abajo) |
| `~/.gopencode/model.json` | Modelos favoritos, recientes y el modelo seleccionado |
| `~/.gopencode/providers.json` | Proveedores personalizados guardados |
| `~/.gopencode/modulekeys.json` | Claves pegadas de módulos (p. ej. CommandCode), archivo 0600 |
| `~/.gopencode/sessions.db` | Sesiones persistidas (SQLite) |
| `~/.gopencode/skills/` | Skills globales, una carpeta por skill |
| `~/.gopencode/commands/` | Comandos slash (`*.toml`), uno por archivo |
| `~/.gopencode/AGENTS.md` | Instrucciones globales (con `~/.claude/CLAUDE.md` como respaldo si no existe) |
| `~/.gopencode/rewind/` | Instantáneas de `/rewind`, una por sesión y checkpoint |
| `~/.gopencode/tool-output/` | Salidas completas de herramientas retenidas (7 días) |
| `~/.gopencode/migration.json` | Registro de la migración desde la ubicación antigua |

Lo del proyecto vive bajo el proyecto: `<proyecto>/.gopencode/skills/`
y `<proyecto>/.gopencode/commands/`. Las instrucciones del proyecto
son `AGENTS.md` (gana por directorio; `CLAUDE.md` solo vale donde
no hay `AGENTS.md`), buscadas desde el directorio de trabajo hacia
arriba hasta `$HOME`.

### Ubicación antigua (legado, solo como nota)

Antes la configuración estaba en `%APPDATA%\gopencode` en Windows
(`~/.config/gopencode` en Linux). Al arrancar, gopencode migra su
contenido una sola vez a `~/.gopencode` y deja la carpeta vieja en
su sitio, nunca la borra. Si la nueva ya tiene contenido, la nueva
gana. No escribas nunca en la ubicación antigua.

### Sesiones

Las sesiones se guardan en `~/.gopencode/sessions.db` (SQLite, forma
`session_v2` / `session_message` de opencode), junto a `model.json`.
Un tab nuevo tiene un id en memoria (`s1`, `s2`, …) hasta su primer
guardado, cuando recibe un id duradero (`ses_…`). Se reanudan con
`/sessions`, `/resume` y `/continue`. `/rewind` guarda sus
instantáneas en `~/.gopencode/rewind/<sessionID>/<checkpointID>/`
(`meta.json` + `files/` con el contenido previo al turno).

## Ajustes (`settings.json`)

Todo en `~/.gopencode/settings.json`. Las claves que existen:

- `permissionsMode`: `"ask"` (por defecto) o `"full access"`. En
  `/settings` la fila Permissions muestra `"auto accept"` cuando es
  `"full access"`: el modelo lee, escribe y ejecuta sin preguntar.
- `subagents`: `"on"` (por defecto) u `"off"`. Con `"off"` la
  herramienta `task` ni siquiera se declara al modelo: el modelo
  principal hace todo. Pensado para modelos locales llama.cpp, sin
  caché KV compartida entre peticiones paralelas. Se cambia en
  `/settings`, fila Advanced → Subagents.
- `modules.disabled`: `{"modules": {"disabled": ["commandcode"]}}`.
  Un módulo listado ahí no se registra al arrancar: su proveedor no
  aparece en `/models` ni en `/login`, sin recompilar. Se gestiona
  en `/modules`, en la fila Enabled de su pantalla de preferencias
  (`/settings` → Advanced → Modules → el módulo) o editando
  `settings.json`. Esa sección Modules lista cada módulo compilado
  y Enter abre su pantalla: Enabled/Version del host más las filas
  que el módulo declara; desactivado sigue visible, apagado y
  editable, y borrar el módulo del binario borra su sección.
- `skillsSeeded`: `{"version": N, "installed": ["gopencode",
  "ponytail", …]}`. Registro de la instalación inicial de skills;
  no lo edites a mano.
- `maxSteps`: tope de rondas del bucle del agente. Por defecto 30;
  se limita a 1–200.
- `commandcode`: `{"zdr": true, "effort": "high"}`. Opciones del
  módulo CommandCode: retención cero de datos y esfuerzo de
  razonamiento (`low`, `medium`, `high`, `xhigh`, `max`; vacío es
  el valor por defecto del gateway). Solo se guardan los valores no
  por defecto. Se editan en `/settings` → Advanced → Modules →
  Command Code (ya no son filas fijas de Advanced); el módulo las
  lee él mismo al construir cada transporte, y `CMD_ZDR=1` en el
  entorno fuerza la retención cero.
- `mcpServer`: `{"port": 8765, "idleSeconds": 60, "tunnel": true}`.
  Opciones del módulo servidor MCP, editables en `/settings` →
  Advanced → Modules → MCP server (estado, Connection URL, túnel
  público, puerto, Linked agents, idle timeout, Restart/Stop).
  Puerto y túnel aplican al reiniciar el servidor; el idle
  timeout, al instante. Linked agents lista los clientes que se
  han conectado (registro `agents` en `mcpserver.json`, 0600):
  verde conectados, apagados con última vez visto si no, también
  con el servidor parado; ctrl+d en dos pasos olvida solo la
  entrada (pestañas/tareas intactas) y reconectar lo vincula de
  nuevo. Sin fila Add ni poda automática. Enter en una fila
  asigna un nombre personalizado (solo display: identidad,
  pestañas y tareas no cambian; se ve en la lista, el título de
  su pestaña, la etiqueta verde, la tira y los rastros, y en
  `name` de `get_status`/`list_sessions`, con `reported_name`
  intacto); vaciarlo revierte al reportado. Un nombre que otro
  agente ya tiene no se reemplaza al primer Enter: el prompt
  avisa quién lo tiene y pide Enter otra vez para confirmar y
  reemplazarlo; el desplazado vuelve a su reportado.

## Modelos y proveedores

- `model.json` guarda `favorite`, `recent` y `selected`. Las claves
  de modelo son `"proveedor/modelo"` (p. ej. `"fake/auto"`). El
  último modelo elegido persiste entre cierres y reaperturas.
- Proveedores personalizados: se crean y editan en `/login`,
  sección **Custom** (“Add custom provider”, o “edit provider” en
  uno guardado). Cada uno tiene nombre, base URL, API key y ventana
  de contexto opcional; el id es el nombre en minúsculas con
  guiones (`"Mi Proveedor"` → `"my-provider"`) y se mantiene aunque
  se renombre. La lista de modelos se obtiene de
  `GET {baseURL}/v1/models`. Se guardan en `providers.json`.
- Módulos de proveedor (hoy solo **CommandCode**): aparecen en
  `/login`, sección **Modules**, con una fila para pegar la API key
  y, si el módulo lo soporta, otra para entrar con el navegador.
  La clave pegada se guarda en `modulekeys.json` como
  `{"commandcode": "user_…"}` y gana sobre la variable de entorno
  del módulo; una clave vacía borra la entrada. Un proveedor de
  módulo vive solo en memoria: nunca se escribe en
  `providers.json` ni se edita como proveedor personalizado.
  Para desactivar un módulo sin recompilar: `/modules` o
  `modules.disabled` en `settings.json` (ver arriba).
- No hay proveedores integrados con flujo de login real: `/login`
  solo muestra Custom y Modules a propósito.

## Skills: la regla del nombre

Una skill es un **directorio con un `SKILL.md`** dentro. La regla
que no se puede olvidar:

> El `name` del frontmatter de `SKILL.md` TIENE que coincidir
> exactamente con el nombre del directorio. Si no coincide,
> gopencode **ignora la carpeta entera** y `/skills` avisa con un
> warning. Esto ya le pasó al usuario con una carpeta
> `videos-explicativos-skill` cuyo `name` era
> `videos-explicativos`: la skill no aparecía en ningún sitio.

El frontmatter es YAML entre dos líneas `---` al inicio del
archivo. Campos que gopencode usa: `name`, `description`,
`argument-hint`, `license`, `allowed-tools`. La `description` es
lo que muestra el catálogo (`/skills` y el prompt del sistema) y
lo que el modelo usa para decidir cuándo cargar la skill: tiene
que decir qué hace y cuándo usarla. `allowed-tools`, si existe,
restringe las herramientas que el turno puede usar mientras la
skill está activa.

Fuentes de skills, en este orden (la primera gana si el id se
repite): proyecto (`.gopencode/skills`) y global
(`~/.gopencode/skills`). Solo esas dos: gopencode NO descubre
skills de otros CLI (ni `~/.claude/skills` ni
`~/.claude/plugins/*/skills/*`); si el usuario quiere una skill
de fuera, la instala con `/skill install <ruta>` y queda copiada
en una de las dos carpetas propias.

Cómo funciona la carga: el catálogo (una línea `id: descripción`
por skill) viaja en el prompt del sistema en cada turno. Cuando
la tarea coincide con una descripción, llamas a la herramienta
`skill` con ese `id`: recibes el cuerpo del `SKILL.md` sin el
frontmatter, más la lista de archivos `references/` con una línea
cada uno, y lees con la herramienta `read` solo la referencia que
importe. Llamar a `skill` **sin id** lista las skills instaladas
(id, descripción y origen) — es la misma lista que muestra
`/skills`. **Nunca uses la shell para listar skills.**

Una skill recién instalada está viva desde el siguiente turno,
sin reiniciar: el catálogo se reconstruye desde el disco en cada
turno.

### Cómo instalar una skill para el usuario

1. Consigue el directorio de la skill (una ruta que el usuario te
   dé, o una skill que `/skills` ya liste).
2. Instálala con `/skill install <id|ruta> [global|project]`
   (por defecto `global` → `~/.gopencode/skills/<id>`; `project`
   → `<proyecto>/.gopencode/skills/<id>`). O copia el directorio
   tú mismo a esa misma ruta con las herramientas de archivos.
3. Verifica antes de darlo por hecho: el directorio contiene
   `SKILL.md` y su `name` del frontmatter es **exactamente igual**
   que el nombre del directorio. Si no coincide, renombra el
   directorio (no el `name`): el `name` es la identidad de la
   skill.
4. Confirma que aparece en `/skills` (o llamando a `skill` sin id)
   y dile al usuario dónde quedó instalada.

Para reponer las skills que trae gopencode: `/skill seed`
instala las del paquete inicial (esta skill `gopencode`, la skill
`gopencode-wiki` y las 7 de ponytail) en `~/.gopencode/skills`, incluidas las que falten
en disco, sin tocar los archivos que ya existen. En el primer
arranque se instalan solas y se registran en `skillsSeeded`; una
skill que el usuario borra no se recrea sola en el arranque —
solo `/skill seed` la recupera.

### Skills que trae gopencode

- `gopencode` (esta): el mapa de gopencode.
- `gopencode-wiki`: instalar una skill desde una URL y
  configurar un servidor MCP.
- `ponytail`, `ponytail-workflow`, `ponytail-audit`,
  `ponytail-review`, `ponytail-debt`, `ponytail-gain`,
  `ponytail-help`: modo desarrollador senior perezoso.

## Modos ponytail

`/ponytail [lite|full|ultra|off]` activa el modo ponytail para
toda la sesión, hasta que el usuario diga `stop ponytail`,
`modo normal` o `/ponytail off`. Sin nivel, mantiene el nivel
actual, o activa `full` si estaba apagado. El modo se ve en el
pie: `Build · modelo · ponytail full`. Decir solo `ponytail` en
el chat carga la skill para ese turno, pero NO activa el modo
persistente — para eso hace falta el comando `/ponytail`.

## Comandos slash (plugin)

Los comandos son archivos `*.toml` con `description` y `prompt`
(con `{{args}}`) en `.gopencode/commands/` (proyecto),
`~/.gopencode/commands/` (global) o, en solo lectura,
`~/.claude/plugins/*/commands/*.toml`. Al invocarlos, su prompt se
inyecta como mensaje del usuario y empieza un turno (salvo
`/ponytail`, que gestiona el modo).

## Lo que NO existe (no lo inventes)

- No hay `/import`: `/export` guarda la conversación en markdown
  o JSON, pero no hay forma de recargarla como sesión.
- No hay multi-idioma: la UI está en inglés como opencode, por
  decisión del usuario. No propongas traducirla.
- No hay shell ni bash propios en Go: gopencode lanza la shell del
  sistema (bash en Linux/macOS, PowerShell o cmd en Windows) y le
  manda los comandos; `grep`/`glob` son nativos en Go.
