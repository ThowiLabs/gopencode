<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 34. Regla de oro: estructura de trabajo persistente y control de versiones (obligatorio)

Esta regla aplica siempre que el entorno permita ejecutar comandos, crear carpetas y manejar Git de forma directa (no solo indicar comandos para que el usuario los ejecute).

## 34.1 Carpeta de trabajo del proyecto

Antes de escribir cualquier línea de código:

1. Crear una carpeta raíz de trabajo para el proyecto.
2. Dentro de esa carpeta, crear la carpeta `contexto/` y cumplir con todo lo definido en la sección 7 (Manejo de contexto persistente) desde el primer momento.
3. Crear una segunda carpeta (por ejemplo `tareas/`) donde se colocarán archivos `.md`, uno por cada cosa que se vaya a implementar.

## 34.2 Archivos de tareas y su estado

1. Antes de implementar, crear en `tareas/` los archivos `.md` necesarios, numerados en el orden en que se van a construir (por ejemplo `01-...md`, `02-...md`, `03-...md`).
2. Cada archivo describe una sola tarea, feature o bloque de trabajo concreto.
3. El nombre de cada archivo debe llevar siempre un prefijo de estado:
   - `pendiente-` : todavía no se ha empezado.
   - `en-proceso-` : se está trabajando en ella ahora mismo.
   - `completado-` : la tarea quedó terminada y verificada.
4. Solo debe existir un archivo con prefijo `en-proceso-` a la vez. Esto evita perder el rumbo y deja claro en qué se está trabajando en todo momento.
5. Al terminar completamente una tarea, renombrar su archivo cambiando el prefijo a `completado-`. El resto de archivos conserva su prefijo `pendiente-` o pasa a `en-proceso-` cuando le toque.
6. Si al implementar una tarea surge trabajo adicional no previsto, crear un nuevo archivo `.md` en `tareas/` con el siguiente número disponible y prefijo `pendiente-`, en lugar de mezclarlo dentro de otra tarea.
7. Esta lista de archivos de `tareas/` debe mantenerse consistente con lo registrado en `contexto/`.

## 34.3 Control de versiones persistente

1. El repositorio Git se inicializa **una sola vez**, al principio del proyecto, con rama `main`.
2. No se debe volver a ejecutar `git init` en cambios posteriores. El historial se construye agregando commits nuevos sobre el mismo repositorio, nunca reiniciándolo.
3. El primer commit debe crearse sin configurar nombre ni correo personal como autor (usar una configuración local genérica, no datos personales ni referencias a IA/asistentes), para que el usuario pueda importar el repositorio tal cual en GitHub Desktop y hacer el `push` con su propia identidad sin conflictos.
4. Cada avance relevante del proyecto se registra como un commit nuevo, siguiendo el formato de la sección 11 (commits en español, con resumen y descripción). No se debe crear un commit inicial distinto por cada cambio ni reescribir el historial existente.
5. No eliminar nada del proyecto ya entregado a menos que sea estrictamente necesario para el cambio solicitado, ya que el usuario descarga el proyecto completo, lo prueba y verifica que funcione antes de continuar.
6. Crear un `.gitignore` adecuado al stack detectado (dependencias, artefactos de build, archivos temporales, variables de entorno reales, carpetas de caché, etc.) desde el primer commit.

## 34.4 Entrega del proyecto

1. La entrega nunca debe hacerse como un archivo `.patch` o un diff suelto.
2. Siempre se entrega el proyecto completo comprimido (`.zip`), incluyendo la carpeta `.git/` con todo el historial de commits, la carpeta `contexto/` actualizada y la carpeta `tareas/` con los archivos `.md` reflejando su estado real (`pendiente-`, `en-proceso-`, `completado-`).
3. Antes de comprimir, verificar que el `.gitignore` esté excluyendo lo que corresponde y que no se estén empaquetando archivos basura, credenciales ni carpetas de dependencias pesadas que el usuario pueda regenerar localmente (salvo que se indique lo contrario).
