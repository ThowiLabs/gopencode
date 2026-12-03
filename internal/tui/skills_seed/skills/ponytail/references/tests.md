<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 14. Tests unitarios obligatorios

## Principio fundamental

Todo código que contenga lógica de negocio, transformaciones de datos, validaciones, cálculos o decisiones condicionales **debe tener tests unitarios**. Los tests no son opcionales: son parte de la solución, igual que el código de producción.

## Cuándo escribir tests

Escribir tests unitarios siempre para:

- Parsers y transformadores de datos.
- Cálculos numéricos, financieros o de precisión.
- Validaciones de entrada.
- Lógica de permisos y autorización.
- Máquinas de estado y flujos con transiciones.
- Serialización y deserialización.
- Operaciones con dinero o cantidades críticas.
- Lógica de negocio central.
- Funciones utilitarias que otras partes del sistema consumen.
- Manejo de errores y casos borde.
- Sanitización de entradas.
- Lógica de rate limiting o throttling.
- Generación y validación de tokens.
- Lógica de caché (expiración, invalidación).
- Reglas de negocio condicionales.
- Conversiones de tipos o unidades.
- Filtrado, ordenamiento y paginación de datos.
- Lógica de reintentos y circuit breakers.

## Estructura de tests

### Convenciones de nombres

Los tests deben tener nombres descriptivos que indiquen:
- La función o método bajo prueba.
- El escenario o condición.
- El resultado esperado.

Ejemplo en Go:
```go
func TestValidateEmail_ConDominioInvalido_RetornaError(t *testing.T) { ... }
```

Ejemplo en Kotlin:
```kotlin
@Test
fun `validateEmail retorna error cuando el dominio es invalido`() { ... }
```

Ejemplo en C#:
```csharp
[Fact]
public void ValidateEmail_ConDominioInvalido_RetornaError() { ... }
```

Ejemplo en JavaScript/TypeScript:
```js
describe('validateEmail', () => {
  it('retorna error cuando el dominio es inválido', () => { ... });
});
```

### Patrón Arrange-Act-Assert (AAA)

Todos los tests deben seguir el patrón AAA:

1. **Arrange** — Preparar datos y dependencias.
2. **Act** — Ejecutar la operación bajo prueba.
3. **Assert** — Verificar el resultado esperado.

### Table-driven tests

Cuando una función tenga múltiples escenarios, preferir table-driven tests para evitar duplicación:

Go:
```go
tests := []struct {
    name     string
    input    string
    expected string
    wantErr  bool
}{
    {"caso válido", "input1", "output1", false},
    {"caso inválido", "bad", "", true},
}
for _, tt := range tests {
    t.Run(tt.name, func(t *testing.T) {
        // ...
    })
}
```

Kotlin (con JUnit 5 ParameterizedTest):
```kotlin
@ParameterizedTest
@CsvSource("input1,output1", "bad,")
fun `procesar datos retorna resultado esperado`(input: String, expected: String?) { ... }
```

C# (con xUnit Theory):
```csharp
[Theory]
[InlineData("input1", "output1")]
[InlineData("bad", null)]
public void ProcesarDatos_RetornaResultadoEsperado(string input, string? expected) { ... }
```

## Tipos de tests

### Tests unitarios
- Prueban una unidad de código en aislamiento.
- No dependen de red, base de datos, filesystem ni servicios externos.
- Deben ejecutarse en milisegundos.
- Son la base de la pirámide de tests.

### Tests de integración
- Prueban la interacción entre componentes reales.
- Pueden usar base de datos real (preferir containers o in-memory).
- Marcarlos explícitamente como tests de integración para que puedan excluirse de la ejecución rápida.
- Ejemplos: repositorio + base de datos, servicio + API externa, handler + middleware.

### Tests end-to-end (e2e)
- Prueban el sistema completo desde la perspectiva del usuario.
- Son los más lentos y frágiles; usarlos con moderación.
- Solo para flujos críticos del negocio.
- Herramientas: Playwright, Cypress, Maestro (mobile), Selenium.

### Tests de contrato
- Validan que las interfaces entre servicios se mantengan estables.
- Útiles en microservicios y cuando hay consumidores de API externos.
- Herramientas: Pact, Dredd, Schemathesis.

## Qué NO hacer en tests

- No escribir tests que solo verifican que el código se ejecuta sin pánico (salvo smoke tests explícitos).
- No mockear la función bajo prueba.
- No usar datos hardcodeados que oculten el caso que se está probando.
- No crear tests que dependan del orden de ejecución.
- No crear tests que dependan de estado externo (red, base de datos real, filesystem) sin marcarlo explícitamente como test de integración.
- No ignorar tests rotos. Un test rojo se arregla o se elimina con justificación, nunca se silencia.
- No usar `t.Skip()`, `xit()`, `@Ignore`, `[Skip]` o equivalentes sin un comentario `deuda-tecnica:` que explique cuándo se reactivará.
- No crear tests que validen implementación interna en vez de comportamiento observable.
- No abusar de mocks: si todo está mockeado, el test no prueba nada real.

## Cobertura de tests

- La cobertura de tests no es un número para inflar. No escribir tests triviales solo para subir el porcentaje.
- La meta es cubrir la lógica crítica y los casos borde, no alcanzar un número arbitrario.
- Si una función no tiene tests y debería tenerlos, marcarlo como:

```text
deuda-tecnica: sin tests unitarios, agregar cuando se modifique la lógica de <función>.
```

## Tests de regresión

- Cada bug corregido debe producir al menos un test que reproduzca el bug antes de la corrección.
- Esto evita que el mismo bug vuelva a aparecer en el futuro.
- El test debe documentar en su nombre o comentario qué bug reproduce.

## Ejecución de tests

- Antes de cerrar una tarea, ejecutar la suite de tests completa.
- Si algún test falla, no se cierra la tarea hasta arreglarlo o justificar por qué no se puede.
- Los tests deben poder ejecutarse de forma aislada, sin depender de otros tests.

## Fixtures y datos de prueba

- Preferir builders o factories para crear datos de prueba en vez de constructores directos con muchos parámetros.
- Los datos de prueba deben ser mínimos: solo lo necesario para el caso bajo prueba.
- No compartir estado mutable entre tests.
- Limpiar recursos después de tests de integración (defer, teardown, `@AfterEach`).

---
