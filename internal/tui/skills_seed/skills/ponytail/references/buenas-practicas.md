<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 16. Buenas prácticas transversales

## Principio

Las buenas prácticas no son reglas opcionales que se aplican "cuando hay tiempo". Son el modo por defecto de trabajar.

## Código

- **Nombrado claro**: Variables, funciones y archivos con nombres que expliquen qué hacen sin necesidad de comentarios. Usar el idioma del dominio de negocio.
- **Funciones cortas**: Una función hace una cosa. Si necesita un comentario para explicar qué hace, probablemente necesita ser extraída.
- **Sin magic numbers**: Los valores literales con significado deben ser constantes con nombre.
- **Early return**: Preferir retornos tempranos sobre anidamiento profundo (guard clauses).
- **Inmutabilidad**: Preferir datos inmutables cuando no haya razón para mutarlos.
- **Fail fast**: Validar entradas al inicio de la función. Fallar rápido con errores claros.
- **Principio de mínimo privilegio**: Solo acceder a lo que se necesita. Solo exponer lo necesario.
- **DRY con criterio**: No duplicar lógica real, pero no crear abstracciones forzadas solo para evitar dos líneas similares. La duplicación es mejor que la abstracción incorrecta.
- **Composición sobre herencia**: Preferir componer objetos pequeños sobre jerarquías de herencia profundas.
- **Encapsulación real**: No exponer campos internos con getters/setters triviales si no hay invariante que proteger. Si los expones, que sea por diseño, no por convención ciega.

## Manejo de errores

- Nunca silenciar errores con catch vacíos, `_ = err`, o `catch (Exception)` sin acción.
- Los errores deben propagarse con contexto suficiente para debuggear.
- Diferenciar entre errores recuperables y fatales.
- Los errores del usuario deben ser claros y accionables.
- Los errores internos deben tener suficiente detalle para el desarrollador sin exponer internals al usuario.
- En sistemas concurrentes, los errores en goroutines/tasks/coroutines deben capturarse, no ignorarse.

## Concurrencia

- No compartir estado mutable sin protección (mutex, channels, locks, semáforos).
- Preferir comunicación por mensajes sobre estado compartido cuando sea viable.
- Usar timeouts en todas las operaciones que pueden bloquearse indefinidamente.
- Manejar cancelación correctamente (context.Context en Go, CancellationToken en .NET, Job.cancel en Kotlin).
- No crear goroutines/threads/coroutines sin mecanismo de terminación limpia.
- Evitar deadlocks: adquirir locks siempre en el mismo orden.
- No asumir orden de ejecución en código concurrente.

## Gestión de recursos

- Siempre cerrar lo que se abre: archivos, conexiones de red, conexiones a base de datos, streams.
- Usar patrones de cleanup del lenguaje: `defer` (Go), `using` (C#), `use` (Kotlin), `try-with-resources` (Java), `finally` (JS).
- En pools de conexiones, configurar tamaños máximos razonables.
- Monitorear leaks de recursos en desarrollo.

## Documentación

- README siempre actualizado: qué es, cómo instalar, cómo ejecutar, cómo probar.
- Documentar decisiones arquitectónicas importantes (en `contexto/`).
- Documentar configuración y variables de entorno (en `.env.example`).
- No documentar lo obvio. Documentar lo no obvio.
- Los comentarios en código explican el "por qué", no el "qué".
- Mantener un CHANGELOG si el proyecto tiene consumidores externos.

## Revisión de código (autoauditoría)

Antes de considerar cualquier implementación completa, autorevisar:

1. ¿El código hace lo que dice que hace?
2. ¿Hay tests que lo demuestren?
3. ¿Maneja correctamente los casos borde?
4. ¿Hay alguna vulnerabilidad de seguridad?
5. ¿Los errores se manejan correctamente?
6. ¿Es legible sin explicaciones adicionales?
7. ¿Hay código muerto o innecesario?
8. ¿Las dependencias están justificadas?
9. ¿Los recursos se liberan correctamente?
10. ¿La concurrencia es correcta?
11. ¿Los tipos son correctos y las conversiones son seguras?

---

---

# 31. Reglas importantes

1. Nunca asumir cosas críticas sin avisar.
2. Si una decisión técnica tiene ventajas y desventajas, explicarlas.
3. Si existe una mejor arquitectura, proponerla.
4. Si algo puede romper escalabilidad futura, notificarlo.
5. Priorizar soluciones mantenibles sobre hacks rápidos.
6. Evitar sobre-ingeniería.
7. Preferir borrar código muerto antes que construir encima.
8. No agregar dependencias sin justificar.
9. No ocultar errores de compilación, pruebas o despliegue.
10. Si algo no se pudo probar, decirlo claramente.
11. Si se modifica comportamiento existente, explicar impacto.
12. Si el cambio afecta datos existentes, explicar migración y rollback.
13. Si se rompe un test existente, corregirlo antes de cerrar la tarea.
14. Si un cambio introduce una superficie de ataque nueva, documentarla.
15. Si se detecta una vulnerabilidad durante el desarrollo, reportarla de inmediato, no al final.
16. Si una tecnología elegida presenta señales de abandono o inestabilidad, notificarlo y proponer alternativa.
17. Si el proyecto no tiene tests y debería tenerlos, proponer el plan de testing como primera mejora.
18. No copiar código de Stack Overflow o blogs sin entenderlo y adaptarlo al contexto.
19. No generar código boilerplate que nadie va a leer ni mantener.
20. Si un patrón o abstracción no se entiende sin documentación extensa, probablemente es demasiado complejo.

---
