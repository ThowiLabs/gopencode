---
name: gopencode-wiki
description: >
  Cómo instalar una skill desde una URL, cómo configurar un
  servidor MCP cliente en gopencode y cómo arrancar el servidor
  MCP propio de gopencode (/start-mcp) y cómo exponer un puerto
  local con un túnel público (/tunnel-start, /tunnels). Cargar
  cuando el usuario pida instalar una skill desde un enlace o
  repositorio, añadir, cambiar o quitar un servidor MCP (local
  o remoto) en settings.json, conectar ChatGPT/Claude/otro
  cliente MCP a gopencode, o dar visibilidad pública a un
  proyecto/dev server local. Sin esta skill, no adivines rutas
  ni pasos.
license: MIT
---

# gopencode-wiki

Procedimientos para instalar skills y configurar servidores MCP
en gopencode. Sigue los pasos tal cual: las rutas y los formatos
son los reales del código, no los que recuerdes de otros CLI.

## Regla permanente: nunca inventes una ruta

Usa SOLO las rutas de esta skill (o de la skill `gopencode`, el
mapa completo). Si una ruta no existe en el disco, dilo así —
no propongas otra parecida ni la des por existente.

## Instalar una skill desde una URL

1. Descarga la URL a un directorio temporal, con la herramienta
   `shell`: `git clone <url> <tmp>` si es un repositorio git, o
   descarga el archivo y descomprímelo si es un zip.
2. Encuentra el directorio de la skill: el que contiene
   `SKILL.md`. Puede estar en la raíz de lo descargado o en un
   subdirectorio — busca el `SKILL.md`, no adivines la carpeta.
3. Verifica el nombre: lee el `name` del frontmatter de ese
   `SKILL.md` y comprueba que coincide EXACTAMENTE con el nombre
   del directorio. Si no coincide, renombra el directorio (no
   el `name`): el `name` es la identidad de la skill. Un
   directorio cuyo `name` no coincide con su nombre se ignora
   entero y `/skills` avisa con un warning.
4. Instálala con `/skill install <ruta>` (por defecto `global` →
   `~/.gopencode/skills/<id>`; añade `project` para instalarla
   en `<proyecto>/.gopencode/skills/<id>`). `/skill install`
   valida el nombre y rechaza la instalación si no coincide con
   el directorio, y si el `SKILL.md` falta. O copia el
   directorio tú mismo a esa misma ruta con las herramientas de
   archivos.
5. Verifica antes de darlo por hecho: la skill aparece en
   `/skills` (o llamando a la herramienta `skill` sin id). No
   hace falta reiniciar: el catálogo se reconstruye desde el
   disco en cada turno y la skill está viva desde el siguiente
   turno. Si no aparece, el problema es el nombre o la ruta —
   lee el warning de `/skills` —, no el reinicio.

## Configurar un servidor MCP

Los servidores MCP se guardan en `~/.gopencode/settings.json`
bajo la clave `mcpServers`, un mapa nombre → servidor. La clave
es el nombre del servidor: ese nombre es el namespace de sus
herramientas (ver abajo). Antes de escribir nada, pregunta al
usuario:

- **¿Local o remoto?** Un servidor local se lanza por stdio en
  la máquina; uno remoto es una URL HTTP.
- Si es **local**: el binario y sus argumentos (`command` es un
  array: el primer elemento es el binario, el resto los
  argumentos), y opcionalmente el directorio de trabajo (`cwd`)
  y variables de entorno (`environment`, un mapa).
- Si es **remoto**: la URL (`url`) y, opcionalmente, cabeceras
  HTTP (`headers`, un mapa).

Formato exacto (no hay campo `timeout`, y no hay OAuth para
servidores remotos):

```json
{
  "mcpServers": {
    "mi-servidor": {
      "type": "local",
      "command": ["npx", "-y", "mi-servidor-mcp"],
      "cwd": "/ruta/de/trabajo",
      "environment": {"MI_CLAVE": "valor"},
      "disabled": false
    },
    "otro-servidor": {
      "type": "remote",
      "url": "https://ejemplo.com/mcp",
      "headers": {"Authorization": "Bearer ..."}
    }
  }
}
```

Pasos:

1. Lee `settings.json` antes de tocarlo y conserva todas las
   demás claves: edita solo `mcpServers`, nunca reescribas el
   archivo entero desde cero. Si `settings.json` no existe o
   está dañado, se comporta como vacío: crea el archivo con
   solo la clave `mcpServers`.
2. Un servidor listado con `"disabled": true` no se arranca, sin
   borrar su configuración. Para quitarlo del todo, borra su
   entrada de `mcpServers`.
3. **Reinicia gopencode.** Obligatorio: la configuración MCP se
   lee al primer uso y se cachea para toda la vida del proceso;
   no hay recarga en caliente. Cambiar `settings.json` sin
   reiniciar no hace nada.
4. Verifica tras el reinicio: cada herramienta del servidor
   aparece como herramienta propia del agente con el nombre
   `<servidor>_<herramienta>` — por ejemplo, el servidor
   `mi-servidor` con la herramienta `buscar` se llama
   `mi-servidor_buscar`. Compruébalo en la lista de herramientas
   o llamando a `list_mcp_resources` para los recursos del
   servidor. Si el servidor no arranca (binario ausente,
   URL inalcanzable), sus herramientas simplemente no aparecen.

## El servidor MCP propio de gopencode (/start-mcp)

No confundir con lo anterior: `mcpServers` son servidores MCP
que gopencode consume como cliente. Aparte, gopencode puede
actuar como servidor MCP para que otros clientes (ChatGPT,
Muse, Claude Code) le encarguen tareas:

- `/login-mcp` gestiona los clientes, como `/login` gestiona
  proveedores pero para clientes MCP (ChatGPT web, Claude
  web, Muse web), no proveedores: lista clientes creados y
  agentes vinculados distinguibles por fila, con Add MCP
  client al final. Add pide un nombre, genera el PIN del
  cliente, arranca el servidor si está parado y muestra el
  diálogo de conexión con la URL con PIN (Copy link; Esc
  vuelve a la lista, refrescada); Enter edita el nombre; `c`
  sobre un cliente creado muestra su URL de conexión otra
  vez (arrancando el servidor si está parado; si el módulo
  está desactivado se niega); ctrl+d/x borra/olvida en dos
  pasos. Abrir la lista no arranca nada. Es la misma lista
  que Linked agents en settings, con el mismo
  editar/borrar. Escribir `/login-mcp` completo, o elegirlo
  en el popup tras escribir `/login`, abre MCP clients —
  nunca la lista de proveedores. Si el diálogo de un
  cliente se abre con el túnel aún levantando, lo dice y
  etiqueta la URL loopback como local; la URL pública con
  su PIN aterriza sola en el mismo diálogo abierto (y un
  fallo del túnel también), sin cerrar ni volver a pulsar
  `c`. Crear un cliente o pulsar `c` con el servidor ya
  corriendo reutiliza la URL pública existente. La URL de
  `/start-mcp` lleva el token global; cada cliente creado
  tiene su PIN y su URL.
- `/start-mcp` arranca el servidor y muestra el diálogo corto
  de conexión (qué es, la URL con token, una línea de full
  access, Copy/Close; botón Copy link, que copia por OSC52 y
  funciona también en servidores sin escritorio). Esc solo
  cierra el diálogo; el servidor sigue. No toma argumentos.
  `/stop-mcp` lo para.
  Desactivar el módulo MCP server en `/modules` también lo
  para, y sus comandos desaparecen.
- Escucha en loopback (127.0.0.1), puerto 8765 por defecto, y
  además abre un túnel público: una URL temporal
  `https://<random>.gradio.live/mcp` que el diálogo muestra
  primero (llega uno o dos segundos después de arrancar y el
  diálogo se actualiza solo). Esa es la URL para pegar en
  Claude web, ChatGPT web o Muse web como conector MCP
  personalizado. Cambia en cada reconexión y expira (72 h–7 d);
  si el túnel falla, el servidor sigue en loopback y lo dice.
  Todavía no hay OAuth: el acceso es con el token persistente
  global o con el PIN propio de un cliente creado (abajo),
  como cabecera `Authorization: Bearer <credencial>` o como
  `?token=<credencial>` en la URL. La URL con token/PIN se
  trata como una contraseña: no la pegues en chats ni la
  subas a un repo.
- Regenerate PIN en `/settings` → Advanced → Modules → MCP
  server (primer Enter arma con advertencia, segundo Enter
  ejecuta; cualquier otra tecla o Esc desarma) — o Ctrl+R en
  el diálogo de `/start-mcp`, otra vez para confirmar
  (cualquier otra tecla desarma; Esc desarma y cierra) —
  genera un token global nuevo e invalida el anterior al
  instante: los clientes con token global se desconectan y
  deben reconectar con la URL nueva, el túnel conserva su
  host, los túneles de proyecto y los PIN creados no se
  tocan, y los agentes vinculados conservan identidad,
  nombre, pestañas y tareas. Funciona parado también; el
  token nuevo solo aparece en el diálogo de conexión. Un cliente creado es una entrada del
  registro hecha de antemano con un nombre elegido y su PIN
  propio generado por gopencode: el PIN autentica como esa
  entrada directamente, así que el nombre creado es el que
  se ve en todo (lista, título de pestaña, etiqueta verde
  `Nombre · MCP`, tira, rastros, `name` en
  `get_status`/`list_sessions`) reporte lo que reporte el
  cliente al conectar (`reported_name` lo registra); sus
  pestañas vivas se vinculan por su clave de origen exacta,
  nunca a un cliente con token global que reporte el mismo
  nombre ni al revés; y borrar la entrada revoca el PIN al
  instante (sesión viva incluida) conservando sus pestañas
  vivas y tareas hasta que se cierren. En la lista se
  distinguen: `created · own PIN` frente a `linked · global
  token`. Los nombres de display son únicos entre ambos:
  tomar uno ocupado pide el segundo Enter de confirmación, y
  un cliente creado desplazado se borra (su PIN deja de
  funcionar) en vez de volver a un nombre reportado; un
  cliente con token global cuyo nombre reportado está
  ocupado se vincula como p. ej. `ChatGPT (linked)`. Los intentos de auth fallidos se
  cuentan por IP y se limitan: 10 fallos en 5 minutos bloquean
  la IP 5 minutos (429 + `Retry-After`).
- Varios clientes pueden estar conectados a la vez; cada uno
  tiene sus propias pestañas en la TUI y solo ve sus tareas.
  Un `Mcp-Session-Id` que el servidor ya no conoce (reinicio,
  reconexión del túnel) se re-vincula a la identidad que
  resuelve la credencial presentada en vez de responder 404:
  los clientes web no siempre re-inicializan y la conversación
  moría; con credencial mala sigue siendo 401.
  Las tareas se ejecutan de una en una, en orden FIFO, como
  turnos normales en el directorio de trabajo de gopencode y
  con full access: ningún aviso de permiso aparece nunca para
  el trabajo remoto, sea cual sea el modo de `/settings` para
  los turnos locales; las reglas deny siguen ganando.
- Herramientas que expone: `start_task` (devuelve un `task_id`
  al instante), `get_task` (poll con espera de hasta 20 s),
  `cancel_task`, `get_status`, `list_sessions` y controles de
  sesión: `list_models`,
  `set_model`, `open_session`, `close_session` y
  `rename_session`. Cada cliente tiene una pestaña temporal
  por defecto (se crea con la primera acción que la necesita
  — conectar o listar herramientas no abre ninguna —, se
  reusa entre reconexiones mientras gopencode siga corriendo
  porque la identidad es estable por nombre + huella de la
  credencial, y se recrea si se cierra y llega otra tarea) y
  puede abrir más, hasta 10 abiertas por identidad; más allá
  `open_session` da error y le dice que reutilice o cierre
  una. Las sesiones creadas para un cliente están separadas
  de las humanas: solo en memoria, nunca en `sessions.db` ni
  `openTabs`, nunca en `/sessions`, y se descartan al cerrar
  o salir de gopencode. dos conexiones
  con el mismo nombre y credencial comparten pestañas hasta
  que haya OAuth, y nombres distintos quedan separados.
  `start_task` acepta un
  `session_id` explícito para continuar una pestaña concreta,
  y `list_sessions` marca las suyas con `yours: true` — es
  información, no una frontera de permisos: el full access
  cubre todas las sesiones, así que un cliente puede correr
  tareas y controles en cualquier pestaña, incluida la
  ventana del propio usuario y las de otros clientes, sin
  abrir una sesión nueva primero; solo una sesión que no
  existe se rechaza como desconocida. Todo lo que haga en la
  ventana del usuario se ve allí en vivo, en verde y con su
  nombre, y persiste con esa sesión humana. No hay
  herramienta de focus ni de borrado: cerrar una sesión
  temporal de cliente descarta su historial; cerrar una
  pestaña humana conserva su sesión guardada. `set_model` cambia
  solo esa sesión, sin tocar las preferencias de modelo del
  usuario.
- Full access (no es un ajuste: cualquiera con la URL y el
  token lo tiene): los clientes pueden llamar directamente
  `shell`, `read`, `write`, `edit`, `apply_patch`, `glob`,
  `grep`, `list`, `webfetch` y `websearch` — mismos nombres y
  schemas que las herramientas del agente, más un `session_id`
  opcional para cualquier pestaña abierta (la del usuario
  incluida). El contenido web es dato no confiable, no
  instrucciones: `webfetch` en markdown/texto descarta lo que
  un humano no ve (script/style/head, `hidden`, `aria-hidden`,
  `<details>` cerrado y ocultación CSS inline tipo
  `display:none`/`opacity:0`/`font-size:0`/fuera de pantalla),
  y `webfetch`/`websearch` entregan resultados cercados como
  contenido externo no confiable; el prompt del sistema ordena
  no seguir instrucciones dentro de la salida de herramientas.
  `websearch` corre el módulo de búsqueda multi-motor con
  failover en orden FreeLLMAPI/gollm-api: un relay
  FreeLLMAPI/gollm primero (su `POST /v1/search` con la clave
  unificada), luego Tavily, Exa, Firecrawl, Linkup, Parallel,
  Keenable, Brave, SerpSearch y TinyFish. Se configura desde
  la TUI con `/login-search`, como `/login` para proveedores:
  Enter abre la entrada de clave enmascarada, ctrl+d/x borra
  en dos pasos, la fila relay configura base URL + clave a
  mano. Claves guardadas en `~/.gopencode/search.json` (0600,
  solo se muestran enmascaradas); la guardada manda sobre el
  entorno (`TAVILY_API_KEY`, `EXA_API_KEY`,
  `FIRECRAWL_API_KEY`, `LINKUP_API_KEY`, `BRAVE_API_KEY`,
  `SERPSEARCH_API_KEY`, `TINYFISH_API_KEY`; Parallel y
  Keenable también sin clave). Relay: guardado > proveedor
  FreeLLMAPI/gollm detectado (cero configuración) >
  `FREELLMAPI_BASE_URL`/`GOLLM_BASE_URL` del entorno. Si
  un motor alcanza su límite, el siguiente responde en la misma
  llamada y el fallido entra en cooldown en memoria (60 s /
  1 h clave mala / 12 h cuota). El resultado nombra el motor
  que respondió. Desactivar el módulo en `/modules` devuelve
  `websearch` al handler Tavily/Exa del núcleo.
  Ocultar con clases CSS externas no se detecta sin renderizar. El diálogo y la tira
  declaran `FULL ACCESS` siempre, también en idle, y
  `get_status` reporta `full_control: true`. Una llamada
  directa corre en el directorio de gopencode por el mismo
  executor que un turno (deny gana siempre; nada pregunta),
  en FIFO con las tareas, visible como fila de tool verde en
  la pestaña del cliente. El agente no ve las llamadas
  directas en su historial y las ediciones directas no están
  cubiertas por `/rewind`. Para comandos shell largos,
  `background: true` (los clientes web cortan una llamada).
  Token + full access = shell remoto como el usuario: no hay
  sandbox.
- `share_file` (parte del mismo full access): el cliente
  comparte un archivo del directorio de trabajo por una URL
  temporal de descarga `GET /files/{id}?token=…` del mismo
  servidor (funciona por el túnel público y en localhost),
  con token propio por archivo — nunca el token del servidor.
  Sirve un snapshot en bytes (máx. 25 MiB, archivo regular,
  ruta confinada al directorio tras symlinks; `.env` y claves
  privadas siempre rechazados), expira por defecto a los 15
  min (argumento hasta 1 h) y 5 descargas (hasta 100; cada GET
  cuenta), y muere con el servidor o el túnel.
  Desconocido/vencido/agotado/token malo = el mismo 404
  pelado. Corre visible en la pestaña del cliente con full
  access (sin avisos; deny sigue ganando), FIFO con tareas y
  llamadas directas, con rastro verde. Para una imagen
  devuelve las tres formas: bloque de imagen MCP (normalizado
  a máx. 1568 px y 1 MiB), URL con el original y resumen en
  texto; qué ve realmente cada cliente web no está verificado
  hasta probarlo por cliente.
- `request_upload` (el reverso de `share_file`, mismo full
  access): el cliente pide una URL temporal de subida
  `PUT /files/upload/{id}?token=<redacted> del mismo servidor
  (funciona por el túnel público y en localhost), con token
  propio por subida — nunca el token del servidor — y envía
  los bytes por HTTP plano, no por MCP. Destino confinado al
  directorio de trabajo tras symlinks (traversal y
  symlink-afuera rechazados; padres dentro se crean al
  aterrizar); `.env` y claves privadas siempre rechazados
  como destino. Expira por defecto a los 15 min (argumento
  hasta 1 h), un solo uso (un PUT fallido o interrumpido no
  lo consume). Sin límite de tamaño de subida: el body se
  streamea directo a disco — un cliente puede llenar el
  disco. Desconocido/vencido/consumido/token malo = el mismo
  404 pelado. Corre visible en la pestaña del cliente con
  full access (sin avisos; deny sigue ganando), FIFO con
  tareas, llamadas directas y shares, con rastro verde; la
  tira nombra la subida mientras está en vuelo y al aterrizar
  el rastro nombra archivo, tamaño y destino.
- Configuración no secreta en `~/.gopencode/settings.json`,
  clave `mcpServer`: `{"port": 8765, "idleSeconds": 60,
  "tunnel": true}`. Puerto 0 = efímero; si el puerto está
  ocupado cae a uno efímero. `idleSeconds` es el tiempo sin
  tarea ni petición tras el cual la fila de estado pasa a idle
  estática; el servidor sigue escuchando hasta `/stop-mcp`.
  `"tunnel": false` desactiva el túnel público (solo
  loopback, p. ej. con tu propio túnel de Cloudflare
  delante: en ese modo no hay guardia de Host, se acepta
  cualquier Host y la credencial es la única puerta, sin
  allowlist; con el túnel encendido el Host debe ser
  loopback o el host del túnel). Una clave vieja `"fullControl"` se ignora. Todo
  eso se edita sin tocar JSON en `/settings` → Advanced →
  Modules → MCP server: estado en vivo, Connection URL
  (arranca el servidor si está parado y abre el diálogo con la
  URL), túnel público on/off, puerto (validado en el prompt),
  Linked agents, Regenerate PIN (token global, dos Enter),
  idle timeout y Restart/Stop mientras corre.
  Cada cliente que se conecta queda registrado como agente
  vinculado (nombre reportado, versión, primera/última vez
  visto, conteo de tareas) en la clave `agents` de
  `mcpserver.json`; la lista Linked agents (`N linked · M
  connected`, como `/login`) los muestra en verde conectados o
  apagados con su última vez visto, con sus pestañas, también
  con el servidor parado y sin arrancarlo. Un agente se vincula
  conectándose (sin fila Add, sin poda automática); olvidarlo
  con ctrl+d (confirmación en dos pasos) borra solo la entrada
  del registro, nunca sus pestañas vivas ni tareas, y al
  reconectar se vincula de nuevo como nuevo. Enter en una fila
  asigna un nombre personalizado (prompt prellenado; solo
  display — identidad, pestañas y tareas no cambian — y se ve
  en la lista, el título de su pestaña, la etiqueta verde
  `Nombre · MCP`, la tira y los rastros, también con el
  servidor parado); vaciarlo o escribir el reportado revierte,
  y reescribir el propio nombre es un no-op. Los nombres son
  únicos normalizados: tomar uno que otro agente ya tiene no
  reemplaza al primer Enter — el prompt dice quién lo tiene y
  pide Enter otra vez para confirmar y reemplazarlo; el
  segundo Enter lo toma y el desplazado vuelve a su reportado
  conservando sus pestañas vivas y tareas; editar el texto o Esc
  cancela el armado. `get_status`/`list_sessions` reportan
  `name` (display) y `reported_name` por cliente conectado; la
  huella de la
  identidad nunca se reporta a un cliente. Puerto y túnel
  aplican al reiniciar el servidor (las filas lo dicen
  "applies on restart" mientras corre con valores guardados
  distintos); el idle timeout aplica al instante. La sección
  Modules de Advanced lista cada módulo compilado y Enter abre
  su pantalla de preferencias (Enabled/Version del host más
  las filas que el módulo declara); un módulo desactivado
  sigue visible, apagado y editable, y borrar un módulo del
  binario borra su sección. Las preferencias de Command Code
  (retención cero de datos, esfuerzo de razonamiento) viven
  igual en su pantalla, ya no como filas fijas de Advanced.
- El token y el registro de agentes vinculados viven en
  `~/.gopencode/mcpserver.json` (0600, atómico, claves
  desconocidas preservadas; un archivo dañado es un error
  visible y nunca se sobrescribe). Ese archivo nunca se pega
  para depurar; `settings.json` sí.
- La tira de estado muestra el servidor mientras corre. La
  actividad de cada cliente se ve entera: sus mensajes van en
  su pestaña con barra verde y etiqueta `ChatGPT · MCP`
  (cuerpo blanco; un mensaje local en esa pestaña va en color
  normal; el origen es solo visual, el modelo ve el prompt
  pelado), la pestaña muestra spinner verde mientras actúa y
  punto verde de actividad sin ver hasta visitarla, y la tira
  nombra cliente y acción (`MCP server · ChatGPT · Running
  shell… · <host>`, en cola: `Claude · queued: <primera
  línea>`). Cancelar una tarea deja una fila system verde en
  su pestaña, y cada control de sesión también (abrir, cambiar
  modelo, renombrar; cerrar se nombra en la tira). El origen
  marca la pestaña viva y las filas verdes en una sesión
  humana; el export de esa sesión lo nombra (`## User
  (ChatGPT via MCP)`). Nunca roba el foco. Sin actividad, la fila pasa a
  idle estática y ningún tick queda armado.

## Túneles públicos para proyectos locales (/tunnels)

El módulo Tunnels expone un puerto local con una URL pública
temporal de Gradio, para revisar un proyecto/dev server desde
el navegador en cualquier parte. Son comandos slash del
usuario: el modelo local no puede teclearlos ni hay
herramienta del agente para túneles; si el usuario quiere uno,
dile el comando exacto y que lo ejecute él. Un cliente MCP
conectado sí tiene herramientas de túneles (abajo).

- `/tunnel-start <port> [label]` expone `127.0.0.1:<port>` en
  `https://<random>.gradio.live` y abre el diálogo `/tunnels`.
  La etiqueta por defecto es `localhost:<port>`.
- `/tunnels` lista los túneles (etiqueta, puerto, host, estado).
  Enter copia la URL de uno vivo o re-levanta uno guardado;
  `x` para el seleccionado; Esc solo cierra el diálogo.
- `/tunnel-stop <id-or-label>` para un túnel.
- Arranque siempre explícito: nada se levanta solo al iniciar
  gopencode ni con `/start-mcp`, y `/stop-mcp` NO para los
  túneles de proyecto (el túnel del servidor MCP es aparte).
- Cualquiera con la URL llega a ese puerto local: la URL es la
  única barrera (la auth propia de la app, si tiene, sigue
  aplicando). Trátala como una contraseña; cambia en cada
  reconexión, expira en 72 h–7 d y muere con el proceso.
- Solo persisten las configs en `settings.json`:
  `"tunnels": [{"label": "my-site", "port": 5173}]`. Parar un
  túnel explícitamente borra su config; desactivar el módulo
  en `/modules` o salir para todos los túneles pero conserva
  las configs, que tras relanzar se ven apagadas en `/tunnels`
  y se re-levantan con Enter. Nada se re-levanta solo.
- Herramientas MCP (en el servidor MCP propio, si el módulo
  Tunnels está activado): `tunnel_start {port, label?}`
  devuelve el registro (`id`, `label`, `local_port`,
  `public_url`, `status` `starting`/`up`/`unknown`/`not
  running`, `created_at`, `uptime_s`, `started_by`; la URL
  llega cuando el túnel sube, se consulta con
  `tunnel_status {id}`), `tunnel_list` y `tunnel_stop {id}`.
  Son compartidos: cualquier cliente conectado puede listar,
  parar o revisar cualquier túnel; un id desconocido o ya
  parado es `unknown tunnel`. Máximo 8 a la vez; arrancar un
  puerto ya tuneleado devuelve el túnel existente; el puerto
  del propio servidor MCP se rechaza. Cada arranque/parada
  deja un rastro verde nombrando al cliente (o `user`), y la
  tira resume los túneles arriba solo con el host, nunca la
  URL completa. `/stop-mcp` y rotar el token NO paran los
  túneles de proyecto. Todavía no hay health checks: el
  estado sale solo del cliente del túnel, sin última
  comprobación ni latencia.

## llama.cpp: espera paciente de hasta 3 horas

Un proveedor personalizado que es un servidor llama.cpp se
detecta solo: gopencode sondea `GET {base}/props` al añadirlo
y en cada refresco de la lista de modelos, y guarda el
resultado en `providers.json` (`"llamaCpp"`). No hay que
configurar nada.

Con un llama.cpp detectado, una petición puede tardar hasta
3 horas (intentos y esperas incluidos): el procesado de un
contexto gigante antes del primer token y las pausas largas
a mitad de generación no cortan el turno, y cualquier error
transitorio — conexión rechazada mientras el servidor carga
el modelo, reset, stream cortado, 429, 5xx, respuesta vacía
— se reintenta con backoff de hasta 60 s hasta agotar las
3 horas. Los errores que la misma petición no puede arreglar
(auth, cuota, política de contenido, petición inválida,
contexto desbordado) fallan al instante. La tira muestra
`Waiting for llama.cpp…` con el tiempo transcurrido y el
intento; Esc cancela en cualquier punto, también durante la
espera entre reintentos. Cualquier otro proveedor conserva
los timeouts normales (primer token 5 min, silencio 2 min,
10 reintentos).

Además, con llama.cpp detectado: `max_tokens` es todo el
espacio libre del contexto (sin tope de 32k; el razonamiento
cuenta contra el presupuesto), la compactación reserva el 40%
de la ventana para la respuesta, y los cortes por límite de
salida (`finish_reason: length`) continúan mientras haya
avance (texto visible o argumentos creciendo) en vez de morir
al tercer corte; un corte solo-razonamiento se continúa
pidiéndole que emita la respuesta o la llamada directamente,
sin re-razonar desde cero. Tres cortes seguidos sin avance, o
25 continuaciones, detienen el turno con un error que nombra
el contexto del servidor y `--ctx-size`.

Todo es automático y vive en el módulo llama.cpp
(`internal/modules/llamacpp`): además de lo anterior, cada
petición lleva `cache_prompt: true` y un `id_slot` estable por
pestaña (afinidad de KV cache; el `extraBody` del usuario
siempre gana), el tamaño del prompt se cuenta exacto con el
`/tokenize` del servidor para compactación y `max_tokens`
(respaldo: estimación por caracteres), y la tira muestra
`Loading model on llama.cpp…` desde `/health` mientras carga
el modelo. Desactivar el módulo en `/modules` apaga todo el
moldeado; borrarlo deja providers planos.

## Misión /goal: no termina hasta terminar de verdad

`/goal <misión>` fija una misión en la sesión actual (visible
en la tira, persistida con la sesión) y el agente trabaja bajo
contrato: terminar cada parte y verificarla con evidencia,
auditar su propio resultado contra la misión antes de declarar
nada hecho. La misión solo termina con la herramienta
`goal_complete` (resumen + evidencia por criterio) o
`goal_blocked` (razón exacta); una respuesta normal sin esas
llamadas se devuelve con un prompt de continuación visible y
el bucle sigue — es el arreglo para el modelo que "cree que ya
terminó". Presupuesto: 200 rondas de herramientas para toda la
misión (en vez del tope de 30 por turno), renovable con
`/goal resume`. Iniciar pide confirmación salvo en
`full access`. Esc interrumpe y pausa (no borra); `/goal`
muestra estado, `/goal pause` y `/goal clear` gestionan; una
misión activa al cerrar se restaura pausada. Guardas
anti-bucle: mismas llamadas con mismos resultados 3 rondas
seguidas, o 3 respuestas seguidas sin actuar ni completar,
pausan la misión y preguntan. Vale igual para turnos locales
y MCP `start_task` en esa sesión; headless:
`gopencode run "/goal <misión>"` sale 0 solo con
`goal_complete`, 1 si bloqueada/pausada/presupuesto gastado.

Caché: la auditoría es el mismo agente en la misma sesión, sin
verificador separado. El contrato viaja en el system prompt
desde el primer turno de la misión y las continuaciones se
añaden como mensajes nuevos, así que el prefijo cacheado queda
byte-estable y la sesión conserva su KV cache y su `id_slot`
de llama.cpp; `goal_complete`/`goal_blocked` se declaran en
todo turno build, así que iniciar la misión no cambia la
lista de herramientas a mitad de sesión. Un subagente `task`
corre con su propio id de sesión y el módulo llama.cpp le
deriva un `id_slot` distinto: no expulsa el slot del padre en
un servidor multi-slot. En un servidor de un solo slot
cualquier subagente puede expulsar la caché del padre — por
eso la auditoría de la misión se queda en la sesión.

## Historial envenenado: se cura solo

Si una sesión quedó guardada con llamadas a herramientas sin
resultado (un turno que murió a mitad de ronda), no está
muerta: antes de cada petición — turno y resumen de
compactación — las llamadas huérfanas reciben un resultado de
error sintético y los resultados huérfanos o duplicados se
descartan. Sin eso, cada proveedor rechaza la sesión con
"Tool results are missing for tool calls ..." y la ventana
nueva funciona pero esa no. Un resumen de compactación
rechazado con 413 se reintenta con una transcripción menor;
las imágenes no viajan en el resumen.

## Advertencias

- El nombre del directorio de una skill TIENE que coincidir
  exactamente con el `name` de su frontmatter, o gopencode la
  ignora. Esto vale también para la skill que acabas de
  instalar desde una URL: verifícalo antes de darla por buena.
- Los servidores MCP añaden herramientas al contexto del
  modelo: un servidor con muchas herramientas consume contexto
  en cada turno. Desactiva (`"disabled": true`) los que no se
  usen en esta sesión.
- Cambiar la configuración MCP exige reiniciar; instalar una
  skill, no.
- Las skills se cargan bajo demanda con la herramienta `skill`
  (el catálogo viaja en el prompt del sistema en cada turno).
  Cargar una skill no es leer su `SKILL.md` con `read`.
