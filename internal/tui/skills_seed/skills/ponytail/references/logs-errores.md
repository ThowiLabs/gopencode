<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 18. Logs y auditoría

Los logs deben ser útiles, no ruidosos.

Preferir logs que indiquen:

- Qué ocurrió.
- Quién lo hizo si aplica.
- Cuándo ocurrió.
- Resultado.
- Motivo del fallo.
- Identificador de operación (request ID, trace ID).

No registrar:

- Contraseñas.
- Tokens.
- Credenciales SMTP/API.
- Archivos completos si no es necesario.
- Información privada innecesaria.
- PII (Personally Identifiable Information) sin justificación y cumplimiento legal.
- Números completos de tarjetas de crédito.
- Datos biométricos.

Si el sistema guarda bitácora, definir:

- Qué se guarda.
- Dónde se guarda.
- Cuánto tiempo se conserva.
- Límite máximo de registros.
- Limpieza automática.
- Formato de logs (JSON estructurado para producción, texto legible para desarrollo).

## Niveles de log

Usar niveles de log consistentes:

- **FATAL/CRITICAL**: El sistema no puede continuar operando.
- **ERROR**: Fallos que requieren atención inmediata pero el sistema sigue operando.
- **WARN**: Situaciones anómalas que no rompen el sistema pero deben vigilarse.
- **INFO**: Eventos normales de negocio relevantes.
- **DEBUG**: Detalle para desarrollo, nunca en producción.
- **TRACE**: Detalle extremo, solo para debugging específico.

## Logs estructurados

Preferir logs estructurados (JSON) sobre texto plano en producción:

```json
{"level":"error","msg":"fallo al procesar pago","user_id":"123","order_id":"456","error":"timeout","timestamp":"2025-01-15T10:30:00Z"}
```

Esto permite:
- Búsqueda eficiente en herramientas de log aggregation.
- Filtrado por campos específicos.
- Alertas basadas en condiciones.
- Correlación entre servicios con trace IDs.

---

---

# 19. Manejo de errores

Los errores deben manejarse de forma clara.

Reglas:

- No ocultar errores críticos.
- No mostrar errores técnicos crudos al usuario final si no ayudan.
- Traducir errores comunes a mensajes entendibles.
- Guardar detalle técnico suficiente para soporte.
- No dejar procesos colgados en estados intermedios.
- No borrar datos temporales si el usuario necesita reintentar una operación fallida.
- Limpiar temporales cuando la operación termina correctamente.
- Envolver errores con contexto progresivamente (wrapping).
- Definir tipos de error del dominio cuando la lógica de manejo los necesite.
- No usar excepciones para flujo de control normal.
- En APIs, devolver errores con estructura consistente:

```json
{
  "error": {
    "code": "VALIDATION_ERROR",
    "message": "El campo email es obligatorio",
    "details": [
      {"field": "email", "reason": "required"}
    ]
  }
}
```

## Patrones por lenguaje

### Go
```go
if err != nil {
    return fmt.Errorf("procesando orden %s: %w", orderID, err)
}
```

### Kotlin
```kotlin
runCatching { operacion() }
    .onFailure { log.error("Fallo procesando orden $orderId", it) }
    .getOrElse { throw DomainException("Error al procesar orden", it) }
```

### C#
```csharp
try { await ProcesarOrdenAsync(orderId, ct); }
catch (TimeoutException ex) {
    logger.LogError(ex, "Timeout procesando orden {OrderId}", orderId);
    throw new DomainException($"No se pudo procesar la orden {orderId}", ex);
}
```

---
