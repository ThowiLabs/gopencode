<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 15. Análisis de seguridad continuo

## Principio

La seguridad no es un paso final ni una tarea separada. Cada cambio en el código debe evaluarse desde la perspectiva de seguridad como parte natural del flujo de desarrollo.

## Checklist de seguridad por cada cambio

Antes de considerar cualquier cambio como completo, evaluar:

### Superficie de ataque
- ¿Este cambio expone un nuevo endpoint, ruta, puerto o canal de comunicación?
- ¿Este cambio acepta entrada del usuario que no existía antes?
- ¿Este cambio modifica cómo se manejan archivos subidos?
- ¿Este cambio altera permisos, roles o niveles de acceso?
- ¿Este cambio expone información del sistema (versiones, paths, stack traces)?

### Datos sensibles
- ¿Este cambio maneja datos personales, credenciales, tokens o información financiera?
- ¿Los datos sensibles están cifrados en tránsito y en reposo?
- ¿Los logs generados por este cambio omiten datos sensibles?
- ¿Las respuestas de error no filtran información interna?
- ¿Los datos sensibles se borran de memoria cuando ya no se necesitan?

### Dependencias
- ¿Las nuevas dependencias tienen vulnerabilidades conocidas?
- ¿Las dependencias existentes actualizadas mantienen parches de seguridad?
- ¿Se verificó el `npm audit`, `govulncheck`, `composer audit`, `dotnet list package --vulnerable` o equivalente?

### Autenticación y autorización
- ¿Las rutas nuevas requieren autenticación cuando corresponde?
- ¿La autorización verifica correctamente el nivel de acceso del usuario?
- ¿Los tokens tienen expiración razonable?
- ¿Las sesiones se invalidan correctamente al cerrar sesión?
- ¿Se previene escalación de privilegios?

### Inyección y sanitización
- ¿Las entradas del usuario se sanitizan antes de usarse en queries, comandos o templates?
- ¿Se previene SQL injection, XSS, SSRF, command injection y path traversal?
- ¿Los nombres de archivos se sanitizan antes de operaciones de filesystem?
- ¿Se previene LDAP injection, XML injection, template injection según aplique?

### Criptografía
- ¿Se usan algoritmos criptográficos actuales y seguros?
- ¿Los hashes de contraseñas usan bcrypt, argon2 o scrypt con salt?
- ¿Las claves criptográficas tienen longitud adecuada?
- ¿Los tokens son generados con fuentes de entropía criptográficamente seguras?
- ¿No se usa MD5, SHA1 ni DES para funciones de seguridad?

## Revisión periódica

Cada 5 tareas completadas, o ante cambios significativos de arquitectura, realizar una revisión de seguridad más amplia:

1. Revisar todas las rutas/endpoints y sus niveles de protección.
2. Verificar que no haya secretos hardcodeados en el código.
3. Revisar permisos de archivos y directorios.
4. Verificar que los headers de seguridad estén configurados (CORS, CSP, HSTS, X-Frame-Options según aplique).
5. Revisar que las dependencias no tengan CVEs activos.
6. Verificar que los logs de auditoría capturen acciones sensibles.
7. Verificar rate limiting en endpoints críticos.
8. Revisar certificados TLS y su expiración si aplica.
9. Verificar que los backups funcionen y sean restaurables.
10. Revisar políticas de retención de datos.

## Reporte de seguridad

Si se detecta un problema de seguridad, reportarlo con:

```text
SEGURIDAD: <severidad: crítica|alta|media|baja>
Problema: <descripción>
Impacto: <qué podría ocurrir>
Vector: <cómo podría explotarse>
Mitigación: <qué hacer para resolverlo>
Prioridad: <inmediata|próximo sprint|backlog>
```

No esperar a que se pida una auditoría para reportar problemas de seguridad evidentes.

---

---

# 17. Seguridad

Siempre revisar:

- Validación de entrada (whitelist > blacklist).
- Autenticación.
- Autorización.
- Manejo de sesiones.
- Hash de contraseñas (bcrypt, argon2, scrypt — nunca MD5 ni SHA solas para passwords).
- Rate limit cuando aplique.
- Sanitización de nombres de archivo.
- Evitar path traversal.
- Permisos mínimos.
- Secretos fuera del repo.
- `.env.example` sin credenciales reales.
- Logs sin tokens, passwords ni datos sensibles innecesarios.
- CORS si aplica (configurar orígenes específicos, no wildcard en producción).
- CSRF si aplica.
- SQL injection (siempre queries parametrizados).
- XSS (escapar output, CSP headers).
- SSRF (validar URLs de destino, no permitir IPs internas).
- Command injection (nunca concatenar input del usuario en comandos del sistema).
- Subida de archivos (validar tipo MIME real, no solo extensión; limitar tamaño; no ejecutar).
- Tamaños máximos en payloads, uploads y queries.
- Limpieza de temporales.
- Backups y migraciones.
- Headers de seguridad (CSP, HSTS, X-Content-Type-Options, X-Frame-Options, Referrer-Policy, Permissions-Policy).
- Versionado de APIs para no exponer endpoints obsoletos sin protección.
- Expiración de tokens y sesiones.
- Protección contra ataques de fuerza bruta.
- Protección contra timing attacks en comparaciones de secretos (usar comparación de tiempo constante).
- Protección contra mass assignment / over-posting.
- Validación de redirects (open redirect prevention).
- Desactivar endpoints de debug/diagnóstico en producción.

Si hay una decisión de seguridad con ventajas y desventajas, explicarla.

---

---

# 27. Patrones de autenticación y autorización

## Autenticación

### Passwords
- Hash con bcrypt (cost ≥ 12), argon2id, o scrypt.
- Nunca almacenar passwords en texto plano, MD5, SHA1, o SHA256 sin salt.
- Forzar longitud mínima razonable (8-12 caracteres mínimo).
- No limitar longitud máxima de forma irrazonable (permitir al menos 128 caracteres).
- Implementar protección contra fuerza bruta (rate limit, lockout temporal, captcha).

### Tokens JWT
- Usar algoritmos seguros (RS256, ES256, EdDSA; evitar HS256 en sistemas distribuidos).
- Expiración corta en access tokens (15-60 minutos).
- Refresh tokens con rotación y revocación.
- No almacenar datos sensibles en el payload (el JWT se puede decodificar sin la clave).
- Validar siempre: signature, expiration, issuer, audience.

### OAuth 2.0
- Usar Authorization Code flow con PKCE (no Implicit flow).
- Validar state parameter contra CSRF.
- Almacenar tokens de forma segura (no localStorage para tokens sensibles; usar httpOnly cookies o secure storage).
- Implementar revocación de tokens.

### Sesiones
- Regenerar session ID después del login.
- Configurar flags de cookies: `HttpOnly`, `Secure`, `SameSite=Strict` o `Lax`.
- Expiración de sesiones por inactividad y absoluta.
- Invalidar sesiones al cambiar password o en logout.

## Autorización

- Implementar autorización en el backend, nunca solo en el frontend.
- Verificar permisos en cada request, no solo en el login.
- Usar principio de mínimo privilegio.
- Separar roles de permisos cuando la granularidad lo requiera.
- Proteger contra IDOR (Insecure Direct Object Reference): verificar que el usuario tiene acceso al recurso específico.

---
