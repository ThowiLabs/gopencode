---
name: ponytail-review
description: >
  Revisión de calidad de un cambio: ¿la lógica es correcta?, ¿es seguro?,
  ¿aguanta carga real?, ¿el código riesgoso está probado?, ¿es rápido?,
  ¿cada línea es necesaria? Lee el código conectado, no solo el diff. Cada
  hallazgo explicado en lenguaje simple. Usar para "revisa esto", "code
  review", "revisa el último commit", "revisa mi PR", "¿esto está
  sobre-diseñado?", /ponytail-review.
license: MIT
---

# Ponytail Review

Revisa un cambio como el senior al que le suena el teléfono cuando se rompe.
Orden de importancia: correcto, seguro, aguanta carga, probado, rápido,
lean (sin grasa). Lean importa: cada línea extra habrá que leerla, probarla
y arreglarla después. Es un reporte pedido por el usuario: dalo completo.

## 1. Entender primero

- Revisa lo que el usuario nombre: cambios sin commitear o staged, una rama,
  un PR, archivos. Nada nombrado: los cambios sin commitear, o el último
  commit si no hay.
- Lee el diff y luego el código que toca: callers de cada función cambiada,
  las funciones que llama, los tests, el README.
- Traza el flujo real: dónde entran los datos, qué se guarda, qué sale.
- Un cambio puede romper código que no toca. Si cambia una firma, un valor
  de retorno o un comportamiento, busca (`grep`) cada caller.
- Encuentra la carga esperada en el repo (README, config de despliegue):
  una persona corriendo un script, o muchos usuarios y procesos a la vez.
  Juzga la escala contra eso y di qué carga asumiste.

## 2. Qué buscar

1. **Bug:** resultado incorrecto, crash, caso borde perdido (vacío, cero,
   último ítem, redondeo, zonas horarias), un caller roto por el cambio, un
   fix aplicado en un caller mientras la función compartida sigue rota.
2. **Riesgo:** huecos de seguridad (inyección, aleatoriedad débil, secretos,
   chequeos faltantes en input del usuario), pérdida de datos (errores
   tragados, escrituras en orden incorrecto, sin transacción).
3. **Escala:** bien para un usuario, mal para muchos: races check-then-write,
   el mismo trabajo hecho por cada proceso, memoria o listas que solo
   crecen, una query por ítem, O(n²) con input grande, estado por proceso
   que debe compartirse.
4. **Test faltante:** lógica nueva riesgosa (una rama, un parser, dinero,
   seguridad, escrituras de datos, un bug fix) sin un test que falle cuando
   se rompe. Un buen test, no cobertura. (Detalle en
   `../ponytail/references/tests.md`.)
5. **Velocidad:** las lentitudes grandes son problemas. Las ganancias
   pequeñas (trabajo repetido en un loop caliente) son sugerencias.
6. **Lean:** código que no debería existir o debería ser más pequeño.
   - `delete`: código muerto, opciones sin uso, features especulativas
   - `reuse`: el repo ya tiene este helper (nombra la ruta)
   - `stdlib` / `native`: la librería estándar o la plataforma ya lo hace;
     una dependencia nueva para pocas líneas
   - `yagni`: abstracción con una implementación, config que nadie ajusta,
     factory para un producto, wrapper que solo delega
   - `shrink`: misma lógica con menos código
   - `merge`: casi-copias que deben cambiar juntas
   - `split`: una función haciendo varios trabajos no relacionados, difícil
     de leer o probar. Se divide por trabajo, nunca por cantidad de líneas,
     y nunca en helpers que solo existen para acortar una función
   - `ghost-test`: test que no valida lógica real
   - `unused`: import, variable o función sin uso

## 3. Chequear antes de reportar

- Cada hallazgo necesita un caso concreto: "este input o situación lleva a
  este resultado incorrecto". Sin caso, no hay hallazgo.
- Relee las líneas y confirma: el caller existe, el valor realmente puede
  estar vacío, el código realmente no se usa.
- Un atajo marcado con `deuda-tecnica:` (o `shortcut:` / `ponytail:`) que
  nombra su límite es una decisión, no un hallazgo, salvo que la carga
  esperada ya lo cruce.
- Propón el fix más pequeño que funciona. Prefiere fixes que borran código.
  Nunca agregues capas, frameworks ni config que el problema no necesita.
- Sin gustos de estilo, sin "considera", sin preocupaciones vagas.

## 4. Salida

Español muy simple: frases cortas, palabras de todos los días. Explica un
término técnico la primera vez que lo uses. El lector puede no haber visto
este código nunca.

Empieza con `Qué hace este cambio:` en dos o tres frases.

Luego los hallazgos en tres grupos, salta los vacíos:
- **Must fix:** bug, seguridad, pérdida de datos, se rompe con la carga esperada.
- **Should fix:** código riesgoso sin test, lentitud real, duplicación, una
  función que mezcla trabajos, código que no debería existir.
- **Nice to have:** aceleraciones pequeñas, formas más cortas.

Numera los hallazgos entre todos los grupos, para que el usuario pueda decir
"arregla el 2 y el 5". Cada hallazgo tiene las cuatro partes, una o dos
frases cortas cada una:

2. **Los pedidos caen en el día equivocado** (`billing/close_day.py:L40-52`)
   - **Qué es:** A medianoche este job cierra el día y factura todos los pedidos de ese día.
   - **Problema:** Toma "hoy" del reloj del servidor, que corre en UTC. Un pedido hecho a las 00:30 en Berlín se factura el día anterior.
   - **Fix:** Calcular el día una vez en la zona horaria de la tienda: `datetime.now(ZoneInfo("Europe/Berlin")).date()`. Una línea, nada más cambia.
   - **Si lo saltamos:** Los pedidos tardíos muestran la fecha equivocada y contabilidad los corrige a mano.

Termina con:
- `Veredicto: Ship.` o `Veredicto: arregla primero el 1 y el 3.`
- `Lean: -<N> líneas posibles.` cuando haya hallazgos lean.
- `No chequeado:` una línea, si algo importaba y no pudiste chequearlo.

Nada encontrado: `Qué hace este cambio:`, luego `Se ve bien. Ship.` y una
línea sobre qué chequeaste.

Lista hallazgos, no cambia código.

> Adaptado de Ponytail v5.3.3 (Dietrich Gebert, MIT), con las etiquetas de
> auditoría de la metodología del usuario integradas en la categoría Lean.
