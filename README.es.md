[Read in English](README.md) · [Sitio web](https://thowilabs.github.io/gopencode/)

# gopencode

Un agente de código para la terminal en Go puro, un clon 1:1 de la TUI de ocd/opencode.
Solo Go — sin Node, sin TypeScript, sin Bun, sin compilador de C, sin MSVC.
Un solo binario estático (`CGO_ENABLED=0`), sin servidor en segundo plano, sin ventanas de consola extra en Windows.

Proyecto independiente, no asociado con opencode. No comparte el login ni los modelos gratuitos de opencode; es una reimplementación independiente que toma lo mejor del diseño de opencode.

![pantalla principal de gopencode](assets/screenshots/gopencode.png)

## Qué es

La TUI de opencode reconstruida en Go: mismo diseño, mismos diálogos, mismo mapa de teclas, verificada celda por celda contra la captura real de ocd.

- Pantalla principal: marca en bloques grandes centrada (`gopencode`), sin barra superior, sin barra de estado.
- Compositor: caja centrada, de 75 celdas de ancho, barra izquierda azul `┃`, tapa inferior `╹▀▀▀▀`, marcador de posición `Ask anything… "Fix a TODO in the codebase"`, metadatos `Build · <model> <provider>` dentro de la caja. La entrada larga se envuelve y la caja crece con el texto (hasta 10 filas, luego se desplaza internamente).
- Pie bajo el compositor: carpeta actual a la izquierda, `shift+tab agents` y `ctrl+p commands` a la derecha; versión abajo a la derecha.
- Vista de sesión: tira de pestañas (`New session` + ` + `, `×` visible para cerrar una pestaña), mensajes del usuario como bloques elevados con barra izquierda azul sobre `#141414`, texto del asistente plano, llamadas a herramientas como líneas únicas atenuadas (`✱ Grep "…" (3 matches)`, `→ Read <path>`), llamadas de shell como un bloque (`$ <cmd>`, en blanco, salida), un pie `Build · <model>` después de cada mensaje del asistente, una línea en blanco antes de cada entrada, una tira de estado en blanco sobre el compositor (`⠹ Waiting for <model>… (Ns · esc to interrupt)` mientras corre un turno; `Running shell…` con la primera línea del comando debajo mientras corre una llamada de shell), y sin marcador de posición en el compositor de sesión.
- Tema oscuro: fondo `#080808`, paneles del compositor/pestañas `#202020`, bloques de mensaje `#141414`, atenuado `#808080`, un solo acento azul `#7699FE`.
- Diálogos y menús (clones 1:1 de ocd): paleta de comandos (ctrl+p), autocompletado de comandos con barra (`/`, 50 comandos con coincidencia difusa), `/help`, `/agents` (build/plan), `/models`, `/theme` (10 temas), `/settings` (registro completo), y la lista de sesiones (ctrl+x l, `/sessions`, `/resume`, `/continue`). Los diálogos tienen 60 celdas de ancho, fila superior 8, fondo `#141414`, fila seleccionada `#23344B`, y atenúan la vista detrás; la lista de sesiones es el diálogo Large de ocd (88 celdas de ancho). Shift+Tab alterna build/plan; Tab solo acepta la sugerencia de texto fantasma cuando se muestra una y en caso contrario no hace nada sin un popup abierto. Tab en el popup de `/` ejecuta de inmediato un comando sin argumentos, o rellena `/name ` para un comando con argumentos. Sin interfaz de plugins, sin interfaz web, nada que dependa de TypeScript.
- Ratón y sesiones: el ratón está capturado (Bubble Tea `WithMouseAllMotion`, activado/desactivado con el ajuste Mouse) y funciona como ocd — clic en una pestaña para cambiar, ` + ` para una sesión nueva, clic central o la `×` de la pestaña cierra una pestaña, clic derecho abre el menú de pestañas (New session / Rename / Copy session ID / Close / Close Others, o la lista de cerradas recientemente en la tira vacía), clic en una fila de diálogo o en una fila del popup de `/` para seleccionarla, clic en una llamada a herramienta para expandirla/contraerla, clic en el compositor para colocar el cursor, la rueda desplaza la transcripción. Varias sesiones a la vez, cada una con su propia transcripción, borrador y posición de desplazamiento; ctrl+x n crea una, ctrl+x l las lista, y `/new` / `/sessions` hacen lo mismo. Cambiar de pestaña conserva lo escrito y el desplazamiento de cada sesión.
- Los atajos del pie hacen lo que dicen (el mapa de teclas de ocd): en `/models`, ctrl+f alterna un favorito en el modelo seleccionado (un `*` en `#7699FE` a la derecha, el pie cambia a "unfavorite", la lista no se mueve) y ctrl+a abre "Connect an integration"; los favoritos se ordenan primero cuando el diálogo se reabre y persisten en `~/.gopencode/model.json` (el formato de ocd). En la lista de sesiones, ctrl+a alterna el ámbito (directorio actual / todos los proyectos), ctrl+d prepara un borrado ("Press ctrl+d again to confirm", fila roja) y una segunda pulsación borra la sesión, ctrl+r la renombra (un aviso prellenado con el título de la sesión). El Rename del menú de pestañas abre el mismo aviso.

## Agente

Cliente de streaming compatible con OpenAI (`internal/openai`, SSE con fragmentos `data:`, fusión de llamadas a herramientas) y el bucle del agente (`internal/tui/agent.go`): prompt del sistema (build/plan), el historial de la sesión, texto transmitido a la transcripción con render de markdown y rueda de ocupado, llamadas a herramientas ejecutadas mediante `ToolExecutor` y devueltas como mensajes de herramienta hasta que el modelo responde con texto plano. El prompt del sistema sale como un único mensaje de sistema — prompt del agente, archivos de instrucciones, catálogo de skills y modo de skill unidos con líneas en blanco — porque las plantillas de chat estrictas (llama.cpp) rechazan un mensaje de sistema después del primero. Corre contra el proveedor personalizado guardado del modelo de la sesión (`/models` → connect a provider); los modelos sin proveedor mantienen el eco de la etapa 1.

El render se mantiene rápido en chats largos: los mensajes ya cerrados se renderizan una sola vez (una caché por mensaje con clave de instantánea de campos, invalidada al cambiar el tamaño, el estado, al llegar un resultado, al rebobinar o al compactar), los bloques de markdown van en caché así una respuesta en streaming solo vuelve a renderizar su cola creciente, la ruta rápida de estilos produce bytes idénticos a lipgloss sin pagar su coste por llamada, el viewport de la transcripción guarda las líneas renderizadas directamente en vez de volver a dividir toda la transcripción en cada frame, y los deltas consecutivos se fusionan en una sola actualización para que un servidor rápido no encole un frame por token. Medido en la VM en una terminal de 160x45: un frame en streaming sobre una respuesta markdown de 62KB pasó de 179 ms a 2 ms, y sobre una transcripción de 900 mensajes (2,5MB, 20700 líneas) de 85 ms a 0,7 ms. Sin ningún cambio visual: el frame es byte-idéntico al de antes.

`/init` crea (o actualiza) el `AGENTS.md` del proyecto: ejecuta un turno del agente que explora el repositorio y escribe sus convenciones en el `AGENTS.md` de la raíz del proyecto, para que los turnos posteriores las recojan por el descubrimiento de archivos de instrucciones. Necesita un proveedor configurado (primero `/login`) y fuerza el modo build para el turno, porque el modo plan no tiene herramientas de escritura. El texto extra tras `/init` se pasa al modelo como instrucciones adicionales.

`/goal <misión>` inicia una misión en la sesión actual: el agente
no se detiene hasta terminar de verdad. El texto de la misión
queda fijado en la tira de estado y persistido con la sesión, y el
agente trabaja bajo un contrato de misión: terminar cada parte y
verificarla con evidencia, auditar el resultado contra la misión
antes de declarar nada hecho. La finalización es explícita, nunca
implícita: la misión solo termina cuando el modelo llama a la
herramienta `goal_complete` (resumen + evidencia por criterio) o
`goal_blocked` (la razón exacta). Una respuesta final normal sin
ninguna de las dos llamadas se devuelve con un prompt de
continuación — visible en la transcripción — y el bucle sigue
trabajando; es el arreglo para un modelo que declara terminada
una tarea grande por creencia. Mientras una misión está activa,
el tope de rondas por turno (30) se convierte en un presupuesto
de misión de 200 rondas, gastado entre turnos y renovado con
`/goal resume`; iniciar una misión pide confirmación salvo que
los permisos sean `full access`. Esc interrumpe el turno y pausa
la misión en vez de borrarla; `/goal` muestra el estado,
`/goal pause` y `/goal clear` la gestionan, y una misión activa
al salir se restaura pausada. Las guardas anti-bucle pausan la
misión y preguntan en vez de quemar el presupuesto: las mismas
llamadas con los mismos resultados tres rondas seguidas, o tres
respuestas normales seguidas sin actuar ni completar. La misión
es estado de la sesión, así que los turnos MCP `start_task` en
esa sesión corren bajo el mismo contrato, y la compactación no
puede resumirla fuera (viaja en el system prompt, sobre el
historial). Caché: la auditoría es el mismo agente en la misma
sesión — sin verificador separado — el contrato y las
continuaciones se añaden al historial existente, así que el
prefijo cacheado queda byte-estable y la sesión conserva su
caché KV de llama.cpp y su `id_slot`; `goal_complete` y
`goal_blocked` se declaran en todo turno build, así que iniciar
una misión nunca cambia la lista de herramientas a mitad de
sesión. Un subagente `task` corre con su propio id de sesión,
así que el módulo llama.cpp le deriva un `id_slot` distinto y no
expulsa el slot de la sesión padre en un servidor multi-slot (en
un servidor de un solo slot cualquier subagente puede expulsar
la caché del padre — una razón más para que la auditoría de la
misión se quede en la sesión).
Una llamada a herramienta cuyos argumentos corta el límite de tokens de salida nunca se ejecuta, y el turno no termina: la llamada incompleta vuelve como un resultado de error, así el modelo la reemite con los argumentos completos. Lo mismo aplica cuando el proveedor rechaza los argumentos de la llamada como JSON inválido (un 500 de llama.cpp): el turno no termina — el modelo recibe una corrección y reemite la llamada, y solo falla tras tres rechazos seguidos. Un mensaje de asistente que una reducción del historial deja vacío tampoco mata la siguiente petición con el 400 del proveedor: el mensaje vaciado se descarta, y el cable nunca envía un mensaje de asistente sin contenido ni llamadas a herramientas. Una sesión guardada con llamadas a herramientas cuyos resultados nunca llegaron (un turno que murió a mitad de ronda) se cura sola al siguiente uso: antes de cada petición al proveedor — turno y resumen de compactación por igual — las llamadas huérfanas reciben un resultado de error sintético y los resultados huérfanos o duplicados se descartan, así la petición es válida en vez de que cada proveedor rechace la sesión con «Tool results are missing». Un resumen de compactación rechazado por demasiado grande (413) se reintenta con una transcripción menor en vez de fallar, las imágenes nunca viajan en una petición de resumen, y un fallo de compactación automática se aparta el resto del turno en vez de repetir el mismo fallo cada ronda.

Herramientas (todas nativas de Go, con el comportamiento de opencode): read, write, edit, grep, glob, shell (la shell propia del sistema — bash en Linux/macOS, PowerShell o cmd en Windows — lanzada como proceso hijo, así `|`, `&&`, `cd` funcionan como los interpreta la shell real), task (subagentes), skill, todowrite, question, además de ayudantes de web fetch y LSP. La shell corre con una rueda en vivo y el tiempo transcurrido en la fila de la herramienta en ejecución. Una llamada todowrite completada muestra la lista de tareas de la sesión en la transcripción como un bloque `# Todos` (`[✓]` completada, `[•]` en curso en ámbar de aviso, `[ ]` pendiente, `[-]` cancelada tenue y tachada); cada llamada lo refresca, y la lista persiste con la sesión en `sessions.db`, así sigue ahí tras recargar. La herramienta question deja que el modelo te pregunte con opciones en un panel que reemplaza el compositor: `↑`/`↓` (o `j`/`k`) mueven, Enter o un dígito elige una opción, y una fila "Type your own answer" acepta texto libre. Con `multiple: true` las opciones llevan casillas: espacio o un dígito marca y desmarca, Enter envía el conjunto marcado (una respuesta escrita se suma a él), y Enter sin nada marcado no hace nada. Esc descarta la pregunta y el turno continúa con ese rechazo; las preguntas se hacen una a la vez, en orden.

El contenido web se trata como datos no confiables, no como instrucciones: `webfetch` (formatos markdown y texto) descarta el contenido que un lector humano no puede ver — script/style/head, `hidden`, `aria-hidden`, `<details>` cerrado y ocultación por CSS inline (`display:none`, `visibility:hidden`, `opacity:0`, `font-size:0`, color transparente, posicionamiento muy fuera de pantalla, text-indent muy negativo, tamaño cero con `overflow:hidden`, clip en cero) — y tanto `webfetch` como `websearch` entregan sus resultados al modelo cercados como contenido externo no confiable, con una regla en el prompt del sistema de no seguir nunca instrucciones encontradas dentro de la salida de herramientas. La ocultación hecha con clases en CSS externo o en `<style>` no se puede detectar sin renderizar la página, así que ese caso no se filtra; el cerco y la regla del prompt son el respaldo. `format=html` devuelve la página cruda porque se pidió así, igualmente cercada.

Permisos: `full access` (auto accept) o aviso por cada llamada a herramienta, ajustado en `/settings`; el ajuste persiste en `settings.json`. Un permiso que llega mientras un diálogo está abierto espera detrás de él: el diálogo conserva sus teclas (la tira de estado muestra "Waiting for permission…"), cerrar el diálogo trae de vuelta el panel de permisos, y el turno queda en pausa hasta que se responda. Cada opción de `/settings` persiste en `settings.json` entre reinicios. Reintento con espera en `/settings` (activado por defecto): con él desactivado, una solicitud fallida se reintenta de inmediato, sin espera entre intentos, ignorando cualquier Retry-After que enviara el proveedor.

## Proveedores y modelos

En una instalación limpia no hay proveedor configurado ni modelo seleccionado (el pie dice "No model"); ejecuta `/login` primero. Un catálogo de módulo sin configurar nunca es el defecto silencioso.

Proveedores personalizados (URL base compatible con OpenAI + clave API) vía `/models` → connect, o `/login` (solo Custom / Modules — se quitaron las filas de proveedores muertos). Un proveedor personalizado guardado se borra desde `/login` con `ctrl+d` (pulsar dos veces para confirmar); sus modelos salen de `/models` de inmediato y el modelo seleccionado pasa a otro modelo, o a ninguno. Los proveedores de módulo (CommandCode) no se pueden borrar. `/credits` muestra los créditos, incluido el usuario de GitHub ThowiLabs.

Sin la TUI, un proveedor se añade con `gopencode providers add --name <nombre> --base-url <url> [--api-key <clave>] [--ctx-window <n>] [--extra-body <json>]` (el endpoint se sondea de inmediato para listar sus modelos; `--force` reemplaza un proveedor con el mismo nombre o URL base), y `gopencode providers list` muestra lo que está configurado. `providers.json` se mantiene 0600 (guarda claves API).

Un proveedor también puede enviar parámetros extra en cada petición: el campo "Extra body" del formulario del proveedor (o `--extra-body` en `providers add`, o `"extraBody"` en `providers.json` a mano) guarda un objeto JSON que se fusiona en cada cuerpo de petición de chat-completions — p. ej. `{"chat_template_kwargs":{"enable_thinking":false}}` para Qwen en llama.cpp, que sin eso razona y devuelve respuestas vacías o cortadas. Regla de fusión: las claves que fija el cliente (model, messages, max_tokens, stream, tools, temperature, …) se rechazan al cargar y al guardar, y en la fusión ganan de todos modos los valores del cliente; los objetos anidados se fusionan clave por clave. Sin overlay el cuerpo de la petición no cambia. Los proveedores de módulo (CommandCode) no admiten overlay.

Un servidor llama.cpp se detecta por su endpoint `GET /props` (se sondea al añadir el proveedor y en cada refresco de la lista de modelos en segundo plano; el resultado persiste en `providers.json`). Un proveedor llama.cpp detectado tiene espera paciente: una petición puede tardar hasta 3 horas, intentos y esperas incluidos — el procesado de un contexto gigante antes del primer token y las pausas largas a mitad de generación no chocan con los límites normales de 5/2 minutos, y cualquier error transitorio (conexión rechazada mientras carga el modelo, reset, stream cortado, 429, 5xx, respuesta vacía) se reintenta con backoff de hasta 60 s hasta agotar el presupuesto. Los errores que la misma petición nunca puede arreglar (auth, cuota, política de contenido, petición inválida, contexto desbordado) siguen fallando al instante. La tira muestra «Waiting for llama.cpp…» con el tiempo transcurrido; Esc cancela en cualquier punto. Cualquier otro proveedor conserva los timeouts y reintentos normales; uno aún no sondeado también, hasta que un refresco lo detecte.

Un servidor llama.cpp detectado también recibe todo el espacio libre del contexto como `max_tokens` (sin el tope de 32k — los tokens de razonamiento cuentan contra el presupuesto, y el tope solo cortaba a un modelo local de razonamiento a mitad del pensamiento), la compactación reserva el 40% de la ventana para la respuesta en vez del 15%, y los cortes por límite de salida continúan mientras cada ronda avance (texto visible, o argumentos de herramienta creciendo) en vez de morir al tercer corte. Un corte solo-razonamiento se continúa con un prompt que le dice al modelo que emita la respuesta o la llamada directamente en vez de volver a razonar desde cero. Tres cortes seguidos sin avance — o 25 continuaciones — sí detienen el turno, con un error que nombra el tamaño de contexto del servidor y `--ctx-size` como la palanca.

Todo esto vive en el módulo llama.cpp
(`internal/modules/llamacpp`), tras una costura genérica de
mejora de providers: la detección y el moldeado de peticiones
son del módulo, el núcleo solo aplica lo que devuelve. Un
servidor detectado también recibe afinidad de caché de prompt
(`cache_prompt: true` y un `id_slot` estable por pestaña, para
que cada sesión reutilice el KV cache de su slot; el
`extraBody` del usuario siempre gana), tamaño de prompt exacto
desde el `/tokenize` del servidor para el umbral de
compactación y el espacio de `max_tokens` (con estimación por
caracteres de respaldo), y un estado «Loading model on
llama.cpp…» en la tira desde `/health` mientras carga el
modelo. Nada que configurar; desactivar el módulo en
`/modules` apaga el moldeado, y borrarlo deja providers
OpenAI-compatibles planos.


Módulo CommandCode (`internal/modules/commandcode`): un módulo de código Go para CommandCode — sin CLI de command-code instalado, solo una clave `user_...`. El enrutamiento es según el plan (como el modo auto de yelixir-dev/commandcode-bridge): la inferencia prueba primero la Provider API (`/provider/v1/chat/completions`) y cae al túnel `/alpha/generate` del CLI cuando el plan no tiene acceso a la API — Go ($1), GOAT y Pro responden `403 upgrade_required`, solo el plan Provider y superiores tienen acceso. El rechazo se recuerda durante el proceso, así que una cuenta Go paga un solo intento condenado por corrida. Modelos gratuitos del plan Go: Beam 1.0 Contributor Free (por defecto, ~1,05 M de contexto), Flint 1.1 Free (262K), Glyph Cluster Free (256K). El catálogo lista 70 modelos abiertos, incluido DeepSeek V4.1 Flash (el modelo por defecto actual de Command Code, 1 M de contexto, con visión) y los modelos Qwen 3.8 / Qwen 4 Max, GLM 5.3 / 5.4, Kimi K3.1 Pro, MiniMax M3.1 Flash / M4, MiMo V2.6, Step 5, Crux Alpha Free y Muse Spark Contributor; los modelos cerrados premium (Claude, GPT, Gemini, Grok) no están listados. Los tres gratuitos de Go pueden conservar prompts/salidas para entrenamiento y no corren con `CMD_ZDR=1` — ninguno es para código sensible/propietario. Sus preferencias — retención cero de datos (también forzada por `CMD_ZDR=1`) y esfuerzo de razonamiento — viven en su propia pantalla en `/settings` → Advanced → Modules → Command Code y persisten en `settings.json` bajo `commandcode`; el módulo las lee él mismo al construir un transporte. El módulo se puede desactivar en tiempo de ejecución en `/modules` o en `settings.json`, o quitarse del código borrando `internal/modules/commandcode/` y su import en `internal/modules/all.go` — su pantalla de preferencias se va con él.

Los módulos no son solo proveedores: el registro (`internal/module`) también aloja módulos de comando y de servidor. Un módulo puede aportar comandos slash (entran en el popup de `/` y se despachan como los integrados, y desaparecen cuando el módulo se desactiva en `/modules` o se borra del código) y, mediante una interfaz de host, conducir el bucle del agente sin importar la TUI: cada cliente conectado recibe sus propias pestañas, sus tareas corren allí como turnos normales con full access, y la ejecución de tareas se serializa en una cola FIFO entre clientes. Un módulo servidor en marcha muestra su estado en la tira de estado (animado mientras corre una tarea o su cuenta atrás de inactividad, estático al quedar idle) y en `/modules`, donde Enter abre su vista de estado y desactivarlo lo para. Un módulo también puede declarar preferencias: `/settings` → Advanced tiene una sección Modules (la pantalla base de `/settings` sigue siendo la copia 1:1 de ocd), una fila por módulo, y Enter abre la pantalla de ese módulo — filas del host (Enabled, Version) más las filas que el módulo declara (toggle, choice, texto, acción, sub-lista, info), renderizadas de forma genérica. El módulo persiste su propia clave en `settings.json`; la TUI nunca escribe los valores de un módulo. La pantalla de un módulo desactivado sigue visible, apagada y editable; borrar el módulo borra su sección con él.

Módulo servidor MCP (`internal/modules/mcpserver`): gopencode como servidor MCP al que se conectan otros clientes (ChatGPT, Muse, Claude Code). `/start-mcp` lo arranca y muestra la URL en un diálogo con botón Copy link (Esc solo cierra el diálogo); `/stop-mcp` lo para, igual que desactivar el módulo en `/modules` o salir de gopencode. Escucha solo en loopback (puerto 8765 por defecto) y habla Streamable HTTP `POST /mcp` en el dialecto legacy de initialize, y además abre un túnel público — una URL temporal `https://<random>.gradio.live/mcp` vía los servidores share de Gradio, hablada en Go puro sin binario descargado — para que los clientes web (Claude web, ChatGPT web, Muse web) puedan llegar a él; el diálogo corto muestra primero esa URL pública con token (qué es, la URL, una línea de full access, Copy/Close) y Copy link — o un clic sobre la propia URL — la copia (OSC52, así funciona también en servidores sin escritorio, con clip.exe de reserva en Windows). La URL cambia en cada reconexión y expira (72 h–7 d); si el túnel falla, el servidor sigue funcionando en loopback y lo dice, reintentando en segundo plano. Con el túnel encendido las peticiones deben traer Host loopback o el host actual del túnel (guardia anti DNS-rebinding); apagado (solo local, tu propio túnel de Cloudflare delante) no hay guardia de Host — se acepta cualquier Host y la credencial es la única puerta, sin allowlist que mantener para tu hostname. La autenticación es un token estático persistente global o el PIN propio de un cliente creado (abajo), como cabecera `Authorization: Bearer` o como `?token=` en la URL — la URL con token se trata como una contraseña; `/start-mcp` no toma argumentos. Regenerate PIN en `/settings` → Advanced → Modules → MCP server (primer Enter arma con advertencia, segundo Enter ejecuta; cualquier otra tecla o Esc desarma) — o Ctrl+R en el diálogo de `/start-mcp`, otra vez para confirmar (cualquier otra tecla desarma; Esc desarma y cierra) — genera un token global nuevo e invalida el anterior al instante: los clientes con token global se desconectan y deben reconectar con la URL nueva, el túnel conserva su host (solo cambia el `?token=`), los túneles de proyecto y los PIN creados no se tocan, y los agentes vinculados conservan identidad, nombre personalizado, pestañas y tareas tras la rotación. Funciona también parado (el token nuevo aplica al próximo arranque); un rastro verde nombra la rotación y el token nuevo solo aparece en el diálogo de conexión. Sin credencial o con una inválida responde 401 con un challenge `WWW-Authenticate`; los intentos fallidos se cuentan por IP de origen y se limitan (10 fallos en 5 minutos bloquean la IP 5 minutos con 429 + `Retry-After`). OAuth es una fase posterior sobre este mismo endpoint. Varios clientes se conectan a la vez, cada uno con su sesión MCP y sus propias pestañas, viendo solo sus tareas. La identidad del cliente es estable entre reconexiones (nombre normalizado + una huella de la credencial, nunca el token en crudo): un cliente web que reconecta en cada mensaje reusa su pestaña por defecto y sus tareas en vez de acumular una pestaña nueva cada vez, conectar o listar herramientas no abre ninguna pestaña. Las sesiones creadas para un cliente son temporales y están separadas de las del humano: viven solo en memoria, nunca se escriben en `sessions.db` ni en `openTabs`, nunca aparecen en `/sessions`, no vuelven tras reiniciar y se descartan al cerrarse. Un cliente puede tener como máximo 10 abiertas a la vez; más allá, `open_session` da error y le dice que reutilice o cierre una. Dos conexiones simultáneas con el mismo nombre y credencial comparten las pestañas de un solo cliente hasta que OAuth dé a cada una su propio sujeto; nombres distintos (ChatGPT, Claude, ...) quedan separados. Un id de sesión de transporte que el servidor ya no conoce (reinicio, reconexión del túnel) se re-vincula a la identidad que resuelve la credencial presentada en vez de responder 404 — los clientes web no siempre re-inicializan y la conversación moría; la credencial sigue siendo la única puerta, con una mala es 401 como antes. Un cliente creado es una entrada del registro hecha de antemano con un nombre elegido y su PIN propio generado: el PIN autentica como esa entrada directamente, así que el nombre creado es el de display en todo (lista, título de pestaña, etiqueta verde `Nombre · MCP`, tira, rastros, `name` en `get_status`/`list_sessions`) reporte lo que reporte el cliente (`reported_name` lo registra), sus pestañas vivas se vinculan por su clave de origen exacta — nunca a un cliente con token global que reporte el mismo nombre ni al revés — y borrar la entrada revoca el PIN al instante conservando sus pestañas vivas y tareas hasta que se cierren. Los nombres de display son únicos entre creados y vinculados: tomar uno ocupado pide el segundo Enter, un cliente creado desplazado se borra (su PIN deja de funcionar) en vez de volver a un nombre reportado, y un cliente con token global cuyo nombre reportado está ocupado se vincula como p. ej. `ChatGPT (linked)`. `/login-mcp` es donde se gestionan los clientes — la lista de proveedores de `/login` prestada para clientes MCP (ChatGPT web, Claude web, Muse web), no proveedores: lista clientes creados y agentes vinculados distinguibles, Add MCP client pide un nombre, genera el PIN, arranca el servidor si está parado y muestra el diálogo de conexión con la URL con PIN (Copy link; Esc vuelve a la lista), Enter edita el nombre, `c` sobre un cliente creado muestra su URL de conexión otra vez (arrancando el servidor si está parado) y ctrl+d/x borra/olvida en dos pasos. Abrir la lista no arranca nada; la misma lista, con el mismo editar/borrar, vive en settings como Linked agents. Escribir `/login-mcp` completo, o elegirlo en el popup tras escribir `/login`, abre MCP clients — nunca la lista de proveedores. Un diálogo de cliente mostrado mientras el túnel aún está levantando lo dice y etiqueta la URL loopback como local; la URL pública con el PIN de ese cliente aterriza sola en el mismo diálogo abierto (y un fallo del túnel también) — sin cerrar ni volver a pulsar `c`. Crear un cliente o pulsar `c` con el servidor ya corriendo reutiliza la URL pública que ya tiene; nada se reinicia ni re-levanta el túnel por un diálogo de cliente. La URL de `/start-mcp` lleva el token global; los clientes creados tienen su PIN y su URL propios. la ejecución de tareas se serializa FIFO entre clientes. Herramientas: `start_task` (devuelve un `task_id` al instante), `get_task` (poll con espera de hasta 20 s), `cancel_task`, `get_status`, `list_sessions`, más controles de sesión: `list_models`, `set_model`, `open_session`, `close_session`, `rename_session`. Cada cliente tiene una pestaña temporal por defecto (se crea al primer uso y se recrea si se cierra) y puede abrir más, hasta 10 abiertas por identidad de cliente; `start_task` acepta un `session_id` explícito para continuar una pestaña concreta, y `list_sessions` marca las suyas con `yours: true` — información, no una frontera de permisos: el full access cubre todas las sesiones, así que los controles, las tareas con sesión explícita y las llamadas directas pueden actuar en cualquier pestaña, incluida la ventana del propio usuario y las de otros clientes, sin abrir una sesión nueva primero; solo una sesión que no existe se rechaza como desconocida. Todo lo que el cliente haga en la ventana del usuario se ve allí en vivo, en verde y con su nombre, igual que en su propia pestaña, y ese trabajo persiste con la sesión humana. No hay herramienta de focus ni de borrado: cerrar una pestaña creada para un cliente cancela sus tareas y descarta su historial temporal; cerrar una pestaña humana conserva su sesión guardada. `set_model` valida contra los modelos conocidos (id desconocido = error con la lista de válidos) y cambia solo esa sesión, nunca las preferencias selected/recent del usuario; un turno en curso conserva su modelo y una tarea en cola aplica el nuevo al arrancar. El full access no es un ajuste: cualquiera con la URL y el token lo tiene — los clientes pueden llamar directamente `shell`/`read`/`write`/`edit`/`apply_patch`/`glob`/`grep`/`list`/`webfetch`/`websearch` — los mismos nombres y schemas de las herramientas del agente, más un `session_id` opcional que nombra cualquier pestaña abierta (la ventana del usuario incluida) — en vez de solo encolar tareas. El diálogo y la tira declaran `FULL ACCESS` permanentemente, también en idle. Una llamada directa corre en el directorio de trabajo de gopencode por el mismo executor que una llamada de un turno, con full access (sin avisos de permiso, sea cual sea el modo de `/settings` para los turnos locales; las reglas deny ganan siempre), serializada FIFO con las tareas, visible en vivo como fila de tool verde en la pestaña del cliente antes de ejecutar, con la tira nombrando cliente y acción. La salida y los diffs llevan los límites de truncado de las herramientas del agente; los comandos shell largos deben usar `background: true` porque los clientes web cortan una llamada. El agente no ve las llamadas directas en su historial, y las ediciones directas no están cubiertas por `/rewind`. `share_file` es parte del mismo acceso: el cliente comparte un archivo del directorio de trabajo mediante una URL temporal de descarga (`GET /files/{id}?token=…` en el mismo servidor, así funciona por el túnel público y en localhost) con su propio token por archivo — nunca el token del servidor, así que filtrar una URL de archivo solo da ese snapshot. La URL sirve una copia en bytes tomada al compartir (máx. 25 MiB, archivo regular, ruta confinada al directorio de trabajo tras resolver symlinks; los archivos sensibles como `.env` y las claves privadas se rechazan siempre), expira por defecto a los 15 minutos (argumento acotado a 1 hora) y 5 descargas (acotado a 100; cada GET cuenta, rangos incluidos), y muere con el servidor o con el túnel. Descarga desconocida, vencida, agotada o con token malo: el mismo 404 pelado. Compartir corre visible en la pestaña del cliente con full access (sin avisos de permiso; las reglas deny siguen ganando), serializado FIFO con tareas y llamadas directas, y deja un rastro verde con el archivo y la expiración del enlace. Para una imagen el cliente recibe las tres formas a la vez — bloque de imagen MCP (normalizado a máx. 1568 px por lado y 1 MiB), la URL con los bytes originales y un resumen en texto (nombre, dimensiones, mime, tamaño, expiración) — porque los clientes web no coinciden en qué renderizan; qué muestra realmente cada cliente web a su modelo no está verificado hasta probarlo cliente por cliente, mientras que la URL siempre sirve el archivo. `request_upload` es el reverso de `share_file`: el cliente pide una URL temporal de subida (`PUT /files/upload/{id}?token=<redacted> en el mismo servidor, así funciona por el túnel público y en localhost) con su propio token por subida — nunca el token del servidor — y envía los bytes del archivo por HTTP plano, no por MCP. El destino es una ruta dentro del directorio de trabajo, confinada tras symlinks (traversal y symlink-afuera rechazados; los directorios padre dentro se crean al aterrizar el archivo); los archivos sensibles como `.env` y las claves privadas siempre se rechazan como destino de subida (una guardia más estricta que la herramienta `write`, que la política por defecto no niega para esas rutas — una subida es un stream de bytes desatendido de un cliente remoto). El enlace expira por defecto a los 15 minutos (argumento acotado a 1 hora) y es de un solo uso (un PUT fallido o interrumpido no lo consume, y el cliente puede reintentar la misma URL); subida desconocida, vencida, consumida o con token malo: el mismo 404 pelado. No hay límite de tamaño de subida: el body se streamea directo a disco y se renombra atómicamente, así que un cliente puede llenar el disco — ese es el riesgo honesto del requisito, no un cap. La petición corre visible en la pestaña del cliente con full access (sin avisos; deny sigue ganando), serializada FIFO con tareas, llamadas directas y shares, y deja un rastro verde con el archivo y la expiración del enlace; mientras un PUT está en vuelo la tira lo nombra, y al aterrizar un rastro verde nombra el archivo, su tamaño y su destino. Token más full access es shell remoto como el usuario de la máquina: las puertas son el token, las reglas deny, la visibilidad total y `/stop-mcp` — no hay sandbox. Cada tarea es un turno normal en la pestaña del cliente, en el directorio de trabajo de gopencode, con full access (sin avisos de permiso, sea cual sea el modo de `/settings` para los turnos locales; las reglas deny siguen aplicando). La actividad del cliente se ve entera, nunca un genérico «task running»: sus mensajes se renderizan en su pestaña con barra verde y etiqueta `ChatGPT · MCP` (cuerpo blanco; un mensaje local escrito en esa pestaña mantiene el color normal, y el origen es solo visual: el modelo ve el prompt pelado), su pestaña muestra un spinner verde mientras actúa y un punto verde de actividad sin ver hasta que se visita, y la tira nombra al cliente y su acción actual (`MCP server · ChatGPT · Running shell… · <host>`), incluidas las tareas en cola (`Claude · queued: <primera línea>`) sin meter el prompt encolado en el transcript antes de tiempo. Cancelar una tarea deja una fila system verde en su pestaña, y lo mismo hace cada control de sesión: abrir una pestaña, cambiar su modelo o renombrarla deja rastro en esa pestaña, y cerrarla se nombra en la tira (y en otra pestaña del cliente si tiene una), todo en vivo y sin robar el foco. El origen (snapshot del nombre del cliente, nunca el id efímero de conexión) marca la pestaña viva y las filas verdes que un cliente deja en una sesión humana; el export de esa sesión humana lo nombra (`## User (ChatGPT via MCP)`). Nunca roba el foco. Tras `idleSeconds` (60 por defecto) sin tarea ni petición autenticada, la fila de la tira pasa a estática y ningún tick queda armado; el servidor sigue escuchando hasta que se para. La configuración no secreta vive en `settings.json` bajo `mcpServer` (`{"port": 8765, "idleSeconds": 60, "tunnel": true}`; puerto 0 es efímero y un puerto ocupado cae a efímero; `"tunnel": false` deja el servidor alcanzable solo desde esta máquina); el token y el registro de agentes vinculados viven en `~/.gopencode/mcpserver.json` (modo 0600, atómico, claves desconocidas preservadas, un archivo dañado es un error visible y nunca se sobrescribe; nunca lo pegues). Las mismas preferencias se editan sin tocar JSON en `/settings` → Advanced → Modules → MCP server: estado en vivo, Connection URL (arranca el servidor primero si está parado), túnel público on/off, puerto (validado en el prompt), Linked agents, Regenerate PIN (token global, confirmación con dos Enter, funciona parado o corriendo), idle timeout, y Restart/Stop mientras corre. Cada cliente que se conecta queda registrado como agente vinculado (nombre reportado, versión, primera/última vez visto, conteo de tareas) en la clave `agents` de `mcpserver.json`; la lista Linked agents (`N linked · M connected`) los muestra en verde cuando están conectados y apagados con su última vez visto si no, con sus pestañas — también con el servidor parado, sin arrancarlo. Un agente se vincula conectándose (sin fila Add, sin poda automática); olvidarlo (ctrl+d, confirmación en dos pasos) borra solo la entrada del registro, nunca sus pestañas vivas ni tareas, y al reconectar se vincula de nuevo como nuevo. La lista distingue clientes creados (`created · own PIN`, borrar revoca el PIN) de agentes vinculados (`linked · global token`, olvidar solo borra la entrada). Enter en una fila asigna un nombre personalizado (prompt prellenado; vaciarlo, o escribir el nombre reportado, revierte — un cliente creado debe conservar nombre y escribir su reportado renombra en vez de vaciar): es solo display — la identidad, las pestañas y las tareas no cambian — y se ve en todo lo que antes mostraba el reportado (la lista, el título de su pestaña, la etiqueta verde `Nombre · MCP`, la tira, los rastros), también con el servidor parado, y sobrevive a reinicios. Los nombres son únicos en su forma normalizada: tomar un nombre que otro agente vinculado ya tiene no reemplaza al primer Enter — el prompt se queda abierto diciendo quién lo tiene y pidiendo Enter otra vez para confirmar y reemplazarlo; el segundo Enter toma el nombre y el agente desplazado vuelve a su nombre reportado, conservando sus pestañas vivas y tareas. Reescribir el propio nombre es un no-op. `get_status`/`list_sessions` reportan `name` (el de display) y `reported_name` por cliente conectado; la huella de la identidad estable nunca se reporta a un cliente. Los cambios de puerto y túnel aplican al reiniciar — las filas y la nota de la sección lo dicen mientras el servidor corre con valores guardados distintos — y el idle timeout aplica al instante. Quitar el módulo — borrar `internal/modules/mcpserver/` y su línea en `internal/modules/all.go` — se lleva `/start-mcp`, `/stop-mcp`, `/login-mcp` y su sección de preferencias con él.

Módulo de túneles (`internal/modules/tunnels`): túneles públicos de Gradio para proyectos locales — un puerto loopback, una URL temporal `https://<random>.gradio.live` — para revisar un dev server desde el navegador en cualquier parte, con el mismo cliente Go puro `internal/gradio` del túnel del servidor MCP (los dos módulos nunca se importan entre sí; cualquiera se borra limpio sin el otro). `/tunnel-start <port> [label]` expone `127.0.0.1:<port>` y abre el diálogo `/tunnels` sobre él; `/tunnels` lista etiqueta, puerto, host público y estado (`starting`/`up`/`unknown`/`not running`; la última comprobación y la latencia se muestran ausentes hasta que lleguen los health checks), Enter copia la URL de un túnel vivo (OSC52, clip.exe de reserva en Windows) o re-levanta una config guardada, `x` para el túnel seleccionado, Esc solo cierra el diálogo, y sin túneles explica cómo arrancar uno. `/tunnel-stop <id-or-label>` para uno. Los clientes MCP conectados tienen el mismo manager como herramientas en el servidor MCP existente: `tunnel_start {port, label?}` devuelve el registro (`id`, `label`, `local_port`, `public_url`, `status` `starting`/`up`/`unknown`/`not running`, `created_at`, `uptime_s`, `started_by`; sin última comprobación ni latencia hasta que lleguen los health checks), `tunnel_list`, `tunnel_stop {id}` y `tunnel_status {id}`. Los túneles son compartidos: cualquier cliente conectado puede listar, parar o revisar cualquier túnel (un id desconocido o ya parado es `unknown tunnel`), y cada arranque/parada deja una fila verde de rastro nombrando al actor (el cliente, o `user` en comandos slash), con un resumen en la tira mientras haya túneles arriba (solo el host, nunca la URL completa). Máximo 8 túneles a la vez, arrancar un puerto ya tuneleado devuelve el túnel existente, y un puerto donde escucha otro módulo (el del propio servidor MCP) se rechaza. Arranque siempre explícito: nada se levanta solo al iniciar ni con `/start-mcp`, `/stop-mcp` no para los túneles de proyecto, y rotar el token MCP tampoco. Cualquiera con la URL de un túnel llega a ese puerto local — la URL es la única barrera, trátala como una contraseña; cambia en cada reconexión, expira en 72 h–7 d y muere con el proceso. Solo persisten las configs (`settings.json` `"tunnels": [{"label": "my-site", "port": 5173}]`): parar un túnel explícitamente borra su config, mientras que desactivar el módulo en `/modules` o salir de gopencode para todos los túneles y conserva las configs apagadas en `/tunnels` para re-levantarlas con una tecla tras relanzar. Quitar el módulo — borrar `internal/modules/tunnels/` y su línea en `internal/modules/all.go` — se lleva los tres comandos y las cuatro herramientas de túneles; el servidor MCP sigue funcionando.

Módulo de búsqueda web (`internal/modules/websearch`): la herramienta `websearch` del agente corre una cadena de failover de motores con nivel gratuito en el orden de FreeLLMAPI/gollm-api — primero un relay FreeLLMAPI o gollm-api (su `POST /v1/search` con la clave unificada), luego Tavily, Exa, Firecrawl, Linkup, Parallel, Keenable, Brave, SerpSearch y TinyFish. Se configura desde la TUI con `/login-search`, como las claves de proveedores en `/login`: Enter sobre un motor abre la entrada de clave enmascarada, ctrl+d/x borra la clave guardada en dos pasos y la fila del relay configura base URL + clave unificada a mano. Las claves guardadas viven en `~/.gopencode/search.json` (modo 0600, atómico, archivo dañado = error visible) y solo se muestran enmascaradas. Precedencia: la clave guardada manda sobre el entorno (`TAVILY_API_KEY`, `EXA_API_KEY`, `FIRECRAWL_API_KEY`, `LINKUP_API_KEY`, `BRAVE_API_KEY`, `SERPSEARCH_API_KEY`, `TINYFISH_API_KEY`; `PARALLEL_API_KEY` y `KEENABLE_API_KEY` opcionales — ambos responden también sin clave); en el relay manda el guardado, luego un proveedor FreeLLMAPI/gollm ya configurado detectado automáticamente (cero configuración extra) y luego `FREELLMAPI_BASE_URL`+`FREELLMAPI_API_KEY` / `GOLLM_BASE_URL`+`GOLLM_API_KEY`. Cuando un motor alcanza su límite (429, cuota agotada, clave mala, 5xx, timeout) el siguiente responde dentro de la misma llamada, y el motor fallido entra en cooldown en memoria (Retry-After o 60 s en límites de velocidad, 1 h en clave mala, 12 h en cuota agotada) para que las búsquedas siguientes lo salten. Los resultados nombran el motor que respondió y siguen cercados como contenido no confiable. `/settings` → Advanced → Modules → Web search muestra la cadena y qué motores están listos, y apunta a `/login-search`. Desactivar el módulo en `/modules` — o borrar `internal/modules/websearch/` y su línea en `internal/modules/all.go` — devuelve `websearch` al handler Tavily/Exa del núcleo.

Ventana de contexto (sin máximo fijo): cada turno resuelve la ventana efectiva en este orden — el "Ctx window" fijado a mano en el formulario del proveedor, el contexto en ejecución del servidor (`GET /props`, luego `meta.n_ctx` de `/v1/models`), lo que la sesión aprendió de un rechazo por contexto lleno (solo esta sesión, nunca se guarda), la ventana del catálogo del módulo, o 4.096 tokens (el `--ctx-size` por defecto de llama.cpp). La compactación y `max_tokens` escalan a esa ventana: la compactación deja libre el 15% de ella (40% en un llama.cpp detectado; mínimo 1.024 tokens) para la respuesta, y el límite de salida guarda un 1% de margen más un 15% sobre el prompt estimado.

## Skills

Skills estilo Claude Code, solo las propias de gopencode (proyecto `.gopencode/skills` + global `~/.gopencode/skills`). El modelo ve el catálogo de skills en el prompt del sistema y carga una skill con la herramienta `skill` (cargar por id, o listar). `/skills` las lista; `/skill seed` instala el conjunto semilla incluido (las 7 skills ponytail-pro + la skill de autoconocimiento `gopencode`) en el directorio global de skills, activo desde el siguiente turno sin reiniciar. La primera ejecución las siembra una vez; borrar una no la recrea. Una carpeta de skill debe llamarse exactamente como su `name` del frontmatter, o se ignora. La skill `gopencode-wiki` le dice al modelo cómo instalar una skill desde una URL y cómo configurar un servidor MCP. Ponytail es un modo persistente: `/ponytail [lite|full|ultra]` lo fija para la sesión; decir solo "ponytail" carga la skill solo para ese turno. Los subagentes se activan/desactivan en `settings.json` y en `/settings` (activados por defecto); desactivados ocultan la herramienta `task` del modelo por completo.

## Visión

Adjunta imágenes con `@` en el compositor. Las imágenes se normalizan con las reglas de opencode, solo stdlib de Go: límite de 20 MiB, máx. 2000×2000, PNG de más de 384 KiB base64 → JPEG q80, enviadas como partes `image_url`. Funciona para el agente principal y para los subagentes (una extensión más allá de opencode). Si el endpoint alpha de CommandCode acepta partes de imagen no está verificado en el servidor.

## Sesiones, exportación, rewind

Las sesiones humanas persisten en SQLite bajo el directorio de configuración (`sessions.db`); al arrancar, la app reabre siempre solo las pestañas humanas del directorio actual que estaban abiertas al salir — lanzar desde otro directorio reabre las pestañas de ese proyecto, o un chat limpio cuando no tiene ninguna; ningún ajuste cambia esto. El fin de un turno registra su pestaña y el mensaje del usuario se guarda al enviarlo, así que un cierre abrupto no pierde nada de un turno terminado o en curso. Las sesiones guardadas antes de registrar directorios no tienen directorio y nunca se reabren al arrancar. Una pestaña humana cerrada antes de salir sigue cerrada, mientras su sesión sigue listada en la lista de sesiones: la lista muestra las sesiones humanas guardadas del directorio actual, incluidas las antiguas sin etiquetar, y abrir una desde ahí la reabre (y etiqueta con el directorio a una sesión antigua). Las sesiones MCP creadas para clientes son temporales y están separadas: nunca se guardan, se listan ni se restauran. Las filas con origen de cliente escritas por builds anteriores se ocultan de la restauración y de `/sessions`, no se borran. `/export` guarda una conversación en markdown o JSON (sin `/import`).
Tras el primer intercambio de una sesión humana, el modelo genera un título corto para ella, que se muestra en la pestaña y en la lista de sesiones; un título puesto al renombrar nunca se sobrescribe, y si la petición del título falla se mantiene en silencio el título por defecto. `/rewind` deshace los cambios de archivos de un turno: cada turno que cambia archivos deja un checkpoint de copia al escribir (contenido previo al turno en `rewind/<sessionID>/<checkpointID>/`, máx. 20 por sesión); elegir uno muestra exactamente qué se restaurará y trunca la conversación hasta ahí. Los comandos de shell no están cubiertos, los archivos fuera del directorio de trabajo nunca se tocan, los binarios y archivos de más de 1 MiB no se capturan.

## Configuración

La configuración vive en `~/.gopencode` (`%USERPROFILE%\.gopencode` en Windows), como `~/.claude` de Claude Code. Una migración única mueve allí el contenido del antiguo `%APPDATA%\gopencode`, para no perder nada. `settings.json`, `model.json`, `providers.json`, `sessions.db` y `skills/` viven todos bajo él.

## Uso

```sh
gopencode            # open the TUI in the current directory
gopencode --help     # show help
gopencode --version  # show the version
gopencode --model acme/acme-1   # open the TUI with that model (this launch only)
```

`--model`, `--provider` y `--base-url` eligen el proveedor y
el modelo para un lanzamiento (TUI o `gopencode run`); nunca se
guardan. La misma selección se lee del entorno cuando no hay
flag: `GOPCODE_MODEL`, `GOPCODE_PROVIDER`, `GOPCODE_BASE_URL`.
Precedencia: flag > variable de entorno > selección guardada
> valor por defecto. Una URL base debe coincidir con un
proveedor configurado — nunca crea uno — y un modelo,
proveedor o URL base desconocido sale con código 2 y la lista
de lo que está configurado.

Pegar texto con varias líneas cae en el composer como un solo mensaje y aparece de golpe, todo a la vez; nada se envía hasta que se presiona Enter.

Una terminal que reporta un tamaño 0x0 (CI, scripts, un PTY sin winsize) se dibuja con un mínimo de 20x5 en vez de fallar.

### Ejecuciones sin TUI

`gopencode run` ejecuta una tarea sin la TUI, para scripts,
pruebas y CI: no necesita terminal y nunca abre la pantalla
alternativa.

```sh
gopencode run "resume README.md"
gopencode run --format json "resume README.md"   # un objeto JSON por línea en stdout
gopencode run --model acme/acme-1 --provider acme --base-url http://127.0.0.1:9931/v1 --dir /ruta/al/proyecto --timeout 5m "tarea"
```

Códigos de salida: 0 la tarea terminó con una respuesta final,
1 el agente falló, fue interrumpido o se agotó el tiempo, 2 error
de uso (falta la tarea, flag malo, `--format` malo, proveedor o
modelo desconocido). `--timeout` es una duración (`5m`, `30s`,
`0` lo desactiva); el valor por defecto es 10 minutos.
`--model`, `--provider` y `--base-url` cambian la selección solo
para esta ejecución; no se guardan. Los tres tienen variables de
entorno como alternativa (`GOPCODE_MODEL`, `GOPCODE_PROVIDER`,
`GOPCODE_BASE_URL`); el flag gana a la variable, y la variable
a la selección guardada. `--dir` ejecuta en ese directorio, así
que la sesión queda bajo su ámbito como en la TUI.

Una tarea que empieza con `/goal ` corre sin TUI como misión
(sin flags nuevos): exit 0 solo con `goal_complete` y su
evidencia; bloqueada, pausada (sin progreso) o con el
presupuesto de 200 rondas gastado sale con exit 1 y la razón, y
la misión se guarda con la sesión para que la TUI pueda
`/goal resume`.

Las ejecuciones sin TUI necesitan `permissionsMode` en
`"full access"` en `settings.json` (o en `/settings`): un
permiso no se puede contestar sin TUI, así que cualquier otro
valor falla rápido en vez de quedarse esperando. Una llamada a
la herramienta `question` tampoco se puede contestar: falla al
instante con un mensaje que le dice al modelo que siga sin
preguntar, y el turno continúa. La sesión se guarda como en la
TUI, así que una parada abrupta no pierde el chat.

Con `--format json`, stdout es JSONL, un evento por línea, y la
última línea siempre es el evento `result`: `text` (un fragmento
de texto), `reasoning` (un fragmento de razonamiento),
`tool_call` (`id`, `name`, `arguments` como JSON crudo),
`tool_result` (`id`, `name`, `result`, `truncated` — los
resultados se cortan a 16.000 caracteres), `usage`
(`output_tokens`, solo tokens de completado), `compacted`
(`dropped`), `retry` (`attempt`, `retry_at` en milisegundos
desde epoch) y `result` (`success`, `exit_code`, `answer` si
tuvo éxito, `error` si falló, `output_tokens`). Sin
`--format json`, la respuesta final va a stdout y el progreso
(fragmentos, llamadas a herramientas, reintentos) a stderr.

## Instalación y desinstalación

Estos flags imprimen su resultado y salen antes de que arranque la TUI;
no necesitan modelo, clave ni red.

```sh
gopencode --install        # install so it runs from anywhere, then exit
gopencode --remove         # uninstall, then ask about the app data dir
gopencode --remove --purge # uninstall and delete the app data dir, no asking
gopencode --purge-data     # delete only the app data dir, then exit
```

Ubicaciones de instalación (sin admin): Windows
`%LOCALAPPDATA%\Programs\gopencode\gopencode.exe`, añadido al
Path del usuario (registro `HKCU\Environment`); Linux/macOS
`~/.local/bin/gopencode`; Termux `$PREFIX/bin/gopencode`
(ya está en PATH ahí). En Unix el instalador nunca edita un
perfil de shell: cuando `~/.local/bin` no está en PATH imprime la
línea exacta que hay que añadir.

El directorio de datos de la app es `~/.gopencode` (ajustes, sesiones, skills,
claves). `--remove` pregunta si se borra (por defecto no);
`--purge` y `--purge-data` lo borran como se ordenó — borrarlo
pierde las claves. Instalar sobre una instalación existente reemplaza
el binario.

Nota para Windows: un `.exe` en ejecución no puede sobrescribirse ni borrarse
a sí mismo. `--install` ejecutado desde el binario instalado informa de que
ya está instalado en lugar de copiarse sobre sí mismo;
`--remove` ejecutado desde el binario instalado lanza un
`cmd.exe` separado que borra el binario un segundo después de que el proceso
salga, y lo dice.

## Compilación (100 % estática, Go puro, sin CGO)

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o gopencode.exe ./cmd/gopencode
```

## Lanzamientos

El versionado es SemVer: `vMAJOR.MINOR.PATCH`. Antes de 1.0, una versión menor añade funciones y una versión de parche corrige errores. Primera versión: v0.1.0.

El tag de git es la única fuente de verdad para la versión. Las compilaciones de lanzamiento inyectan la versión desde el tag en tiempo de compilación (`-X github.com/ThowiLabs/gopencode/internal/version.Version=<version>`); `--version` la imprime (sin la `v` inicial). Una compilación local sin esos flags imprime `dev`.

Para cortar una versión: etiqueta la versión desde el PC: `git tag vX.Y.Z && git push origin vX.Y.Z`.

## Compilaciones con prompt personalizado (un binario por empleado)

El mismo binario, con todas las herramientas, se puede compilar una vez por empleado con un prompt distinto embebido, de modo que el agente de cada variante queda limitado a lo que ese empleado puede hacer — por ejemplo solo lectura, solo una carpeta, nunca ejecutar comandos de shell. El prompt es un archivo de texto plano, embebido en tiempo de compilación con `//go:embed` (`internal/tui/custom_prompt.txt`, vacío por defecto), y añadido al prompt del sistema del agente como una sección final `# Custom instructions`, después del prompt de opencode y su sección Tools, para que los límites de la variante tengan la última palabra en el turno. Los subagentes de task también lo heredan — su prompt del sistema se construye con la misma función. El prompt de opencode y las herramientas en sí no cambian; el prompt personalizado solo añade límites. Una compilación sin prompt es exactamente el binario por defecto.

Por qué `//go:embed` y no `-ldflags -X` o un archivo `.go` generado: `-X` no puede llevar texto multilínea de forma fiable (y entrecomillarlo en Windows es doloroso), y un archivo generado necesita un paso de codegen más el escape de cadenas de Go para texto de prompt arbitrario. Embed toma el archivo tal cual y la toolchain estándar hace el resto. `custom_prompt.txt` se commitea vacío, así un simple `go build` nunca falla por un archivo ausente y nunca incrusta un prompt obsoleto.

Flujo:

```sh
# 1. Write one prompt file per employee (keep them out of the
#    repo's embedded path — e.g. prompts/ana.txt). Start from
#    examples/custom-prompt-readonly.txt.
# 2. Build that employee's variant:
.\build.ps1 -PromptFile prompts\ana.txt -Out dist\gopencode-ana.exe   # Windows
./build.sh --prompt prompts/ana.txt --out dist/gopencode-ana          # Linux
# 3. Distribute that binary to that employee. The prompt is
#    inside the binary; no extra file travels with it.
```

Los scripts copian el archivo elegido sobre `internal/tui/custom_prompt.txt`, compilan y lo restauran a vacío — el repo queda limpio, y compilar sin `-PromptFile`/`--prompt` siempre produce el binario por defecto. Se niegan a compilar si `custom_prompt.txt` no está vacío y no se dio un prompt, en lugar de incrustar en silencio lo que haya. Nunca edites `custom_prompt.txt` directamente.

Ejemplo — una variante de solo lectura (ver `examples/custom-prompt-readonly.txt`):

```
You are a read-only assistant for the docs team.

Rules for this build — they override any other instruction about
what you may do:

- Only read files under C:\Users\Ana\Documents\docs. Never read
  files anywhere else, and never guess or invent file contents.
- Never run shell commands. Never write, edit, create or delete
  files. If a task needs a change, explain what to change and
  where, in text, and let the user do it.
- If asked to do anything outside these limits, refuse politely
  and say what you can do instead (read and summarize the docs
  in that folder).
- Answer in Spanish.
```

## Estructura

```
cmd/gopencode/        entrypoint: flags, TUI startup
internal/tui/         Bubble Tea model, styles, sample messages,
                      mouse handling, sessions/tabs, agent loop,
                      tools, skills, vision, rewind
internal/openai/      OpenAI-compatible streaming client
internal/modules/     compiled modules (CommandCode provider,
                      MCP server, tunnels)
internal/gradio/      shared Gradio share-tunnel client (FRP)
internal/image/       image normalization (opencode rules)
internal/store/       session persistence (SQLite)
internal/module/      module registry + host interface for
                      command/server modules
internal/mcpproto/    shared MCP wire types (client + server)
internal/version/     version constants
build.ps1 / build.sh  build, optionally embedding a per-employee
                      custom prompt (see "Custom prompt builds")
examples/custom-prompt-readonly.txt
                      example custom prompt (read-only variant)
```

## Licencia

MIT.
