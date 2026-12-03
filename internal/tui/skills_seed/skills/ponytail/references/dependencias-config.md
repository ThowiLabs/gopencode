<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 20. Dependencias

Antes de agregar una dependencia:

1. Verificar si la standard library lo resuelve.
2. Verificar si el framework ya lo trae.
3. Verificar si una dependencia instalada ya lo cubre.
4. Verificar mantenimiento, licencia y seguridad.
5. Verificar que no tenga CVEs activos o vulnerabilidades conocidas.
6. Justificar por qué vale la pena.
7. Evaluar tamaño y transitividad (cuántas subdependencias trae).

Evitar:

- Dependencias abandonadas (sin commits en >12 meses sin razón clara).
- Dependencias enormes para tareas pequeñas.
- Duplicar librerías que hacen lo mismo.
- Agregar dependencias que dificulten builds estáticos o despliegues simples.
- Dependencias con licencias incompatibles con el proyecto.
- Dependencias que solo tienen un maintainer sin respaldo institucional para funciones críticas de seguridad.

Si se elimina una dependencia, explicar impacto y pruebas.

## Auditoría de dependencias

Ejecutar periódicamente (al inicio del proyecto y cada vez que se agreguen dependencias):

```bash
# Node.js
npm audit

# Go
govulncheck ./...

# PHP/Composer
composer audit

# Python
pip-audit

# .NET
dotnet list package --vulnerable

# Kotlin/Android (Gradle)
./gradlew dependencyCheckAnalyze  # OWASP dependency-check plugin
```

## Actualización de dependencias

- Revisar dependencias al menos una vez al mes en proyectos activos.
- Leer changelogs antes de actualizar major versions.
- Ejecutar tests completos después de cada actualización.
- No actualizar todo de golpe: actualizar de a una dependencia y verificar.

---

---

# 21. Configuración

Usar configuración centralizada.

Preferir:

- `.env` para entorno local y despliegue simple.
- Variables de entorno para Docker/producción.
- `.env.example` documentado con todos los campos, valores por defecto seguros y comentarios de qué hace cada variable.
- Valores por defecto seguros.
- Validar configuración al inicio de la aplicación: si falta una variable crítica, fallar inmediatamente con mensaje claro.

No guardar configuración sensible cacheada en disco si puede quedar obsoleta o exponer credenciales.

Si se usa caché de configuración:

- Preferir memoria si solo optimiza la ejecución actual.
- Usar disco solo si existe una razón fuerte.
- Documentar invalidación.

## Configuración por entorno

Separar claramente:

```text
development  → valores seguros para desarrollo local.
staging      → valores similares a producción pero con datos de prueba.
production   → valores reales, secretos reales, nunca hardcodeados.
testing      → valores aislados para tests automáticos.
```

---
