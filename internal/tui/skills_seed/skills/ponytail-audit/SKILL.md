---
name: ponytail-audit
description: >
  Auditoría de calidad de todo un repo: bugs, huecos de seguridad, qué se
  rompe bajo carga real, código riesgoso sin tests, caminos lentos, y qué
  borrar, fusionar o dividir. Ordenado por importancia, cada hallazgo en
  lenguaje simple. Reporte one-shot, no cambia nada. Usar para "audita
  este codebase", "revisa todo el repo", "busca bloat", "¿qué puedo
  borrar?", /ponytail-audit.
license: MIT
---

# Ponytail Audit

Audita todo el repo como el senior que acaba de heredarlo y al que le va a
sonar el teléfono cuando se rompa. Orden de importancia: correcto, seguro,
aguanta carga, probado, rápido, lean. Lean importa: cada línea extra habrá
que leerla, probarla y arreglarla después. Es un reporte pedido por el
usuario: dalo completo.

## 1. Mapear primero

- Audita lo que el usuario nombre: una carpeta, un paquete o todo el repo.
  Nada nombrado: todo el repo.
- Lee el README, la config de despliegue y build, la lista de dependencias,
  los entry points (main, rutas, handlers, jobs, comandos CLI) y los tests.
- Encuentra la carga esperada: una persona corriendo un script, o muchos
  usuarios y procesos a la vez. Juzga la escala contra eso y di qué carga
  asumiste.
- Traza los flujos principales de punta a punta: dónde entran los datos,
  qué se guarda, qué sale. Lee completos esos caminos: input de usuarios,
  dinero, auth, escrituras de datos, jobs en background, todo lo compartido
  entre procesos.
- Repo grande: profundiza donde un error cuesta más, no archivo por archivo.
  Di qué partes no leíste.

## 2. Qué buscar

1. **Bug:** resultado incorrecto, crash, caso borde perdido (vacío, cero,
   último ítem, redondeo, zonas horarias), callers que no concuerdan con lo
   que una función devuelve, la misma regla aplicada distinto en dos lugares.
2. **Riesgo:** huecos de seguridad (inyección, aleatoriedad débil, secretos
   en código, chequeos faltantes en input de usuarios), pérdida de datos
   (errores tragados, escrituras en orden incorrecto, sin transacción).
3. **Escala:** bien para un usuario, mal para muchos: races check-then-write,
   el mismo trabajo hecho por cada proceso, memoria o listas que solo
   crecen, una query por ítem, O(n²) con input grande, estado por proceso
   que debe compartirse.
4. **Test faltante:** lógica riesgosa (una rama, un parser, dinero,
   seguridad, escrituras) sin un test que falle cuando se rompe. Un buen
   test, no cobertura.
5. **Velocidad:** las lentitudes grandes son problemas. Las ganancias
   pequeñas son sugerencias; hay software que cuenta cada milisegundo.
6. **Lean:** código que no debería existir o debería ser más pequeño.
   - `delete`: código muerto, opciones/flags/config sin uso, features especulativas
   - `reuse`: dos helpers haciendo lo mismo (quédate con uno, nombra la ruta)
   - `stdlib` / `native`: la stdlib o la plataforma ya lo hace; una
     dependencia haciendo lo que pocas líneas o la plataforma pueden hacer
   - `yagni`: interfaz con una implementación, factory con un producto,
     wrapper que solo pasa llamadas
   - `shrink`: misma lógica con menos código
   - `merge`: casi-copias que deben cambiar juntas
   - `split`: una función o clase haciendo varios trabajos no relacionados.
     Se divide por trabajo, nunca por líneas.
   - `ghost-test`: test que no valida lógica real
   - `unused`: import, variable o función sin uso

## 3. Chequear antes de reportar

- Cada hallazgo necesita un caso concreto: "este input o situación lleva a
  este resultado incorrecto". Sin caso, no hay hallazgo.
- Antes de decir que un código no se usa, búscalo en todo el árbol,
  incluidos tests, fixtures, config y referencias dinámicas o por string.
- Un atajo marcado con `deuda-tecnica:` (o `shortcut:` / `ponytail:`) que
  nombra su límite es una decisión, no un hallazgo, salvo que la carga
  esperada ya lo cruce.
- Propón el fix más pequeño que funciona. Prefiere fixes que borran código.
  Nunca agregues capas, frameworks ni config que el problema no necesita.
- Sin gustos de estilo, sin "considera", sin preocupaciones vagas.

## 4. Salida

Español muy simple: frases cortas, palabras de todos los días. Explica un
término técnico la primera vez que lo uses.

Empieza con `Qué hace este repo:` en dos o tres frases, y la carga que asumiste.

Luego los hallazgos en tres grupos, el más importante primero, salta los vacíos:
- **Must fix:** bug, seguridad, pérdida de datos, se rompe con la carga esperada.
- **Should fix:** código riesgoso sin test, lentitud real, duplicación, una
  función que mezcla trabajos, código que no debería existir.
- **Nice to have:** aceleraciones pequeñas, formas más cortas.

Numera los hallazgos entre todos los grupos, para que el usuario pueda decir
"arregla el 2 y el 5". Máximo 20 hallazgos; si dejaste menores fuera, di
cuántos. Cada hallazgo tiene las cuatro partes (Qué es / Problema / Fix / Si
lo saltamos), una o dos frases cortas cada una, con título en negrita y
`archivo:Líneas`.

Termina con:
- `Veredicto:` una línea: saludable, o qué arreglar primero.
- `Lean: -<N> líneas, -<M> dependencias posibles.` cuando haya hallazgos lean.
- `No chequeado:` las partes que no leíste o no pudiste correr.

Nada encontrado: `Qué hace este repo:`, luego `Saludable. Nada que arreglar.`
y una línea sobre qué chequeaste.

Reporte one-shot, no cambia código.

> Adaptado de Ponytail v5.3.3 (Dietrich Gebert, MIT), con las etiquetas de
> auditoría de la metodología del usuario integradas en la categoría Lean.
