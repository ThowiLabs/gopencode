<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

## .NET / C\#

### Fundamentos
- Usar la versión LTS más reciente de .NET.
- Preferir `async/await` para todas las operaciones I/O.
- Usar `CancellationToken` en todas las operaciones async.
- Seguir convenciones de naming de .NET: `PascalCase` para públicos, `_camelCase` para campos privados.
- Usar nullable reference types (`#nullable enable`).
- Preferir records para DTOs inmutables.
- Usar `IOptions<T>` / `IOptionsSnapshot<T>` para configuración tipada.

### Errores
- No usar excepciones para flujo de control normal.
- Capturar excepciones específicas, nunca `catch (Exception)` sin re-throw o log.
- Usar `Result<T>` pattern cuando los errores son esperados y frecuentes (no excepcionales).
- Incluir contexto en las excepciones custom.
- Usar `ExceptionFilter` o middleware para manejo global de errores en APIs.

### Dependency Injection
- Registrar dependencias con el lifetime correcto:
  - `Transient`: para operaciones stateless y ligeras.
  - `Scoped`: para operaciones por request (repositorios, DbContext).
  - `Singleton`: para servicios stateless compartidos o cachés.
- No inyectar `Scoped` en `Singleton` (captive dependency).
- No resolver dependencias del container manualmente (`GetService`) salvo en factories.

### Entity Framework / Base de datos
- Usar migraciones (`dotnet ef migrations add`, `dotnet ef database update`).
- No usar lazy loading salvo justificación clara.
- Usar `AsNoTracking()` para queries de solo lectura.
- Configurar `DbContext` como Scoped.
- Usar `IQueryable` para componer queries; materializar con `ToListAsync()` al final.
- Revisar queries generadas en desarrollo (`EnableSensitiveDataLogging` en dev).
- Índices en campos frecuentemente filtrados.

### APIs (ASP.NET)
- Usar minimal APIs o controllers según complejidad.
- Validar requests con FluentValidation o Data Annotations.
- Devolver `IActionResult` o `Results` con códigos HTTP correctos.
- Usar `ProblemDetails` (RFC 9457) para errores.
- Documentar con Swagger/OpenAPI.
- Configurar CORS explícitamente.
- Usar middleware de rate limiting built-in (.NET 7+).
- Configurar `JsonSerializerOptions` de forma centralizada.

### Testing
- Usar xUnit (preferido), NUnit, o MSTest.
- Usar `WebApplicationFactory<T>` para tests de integración de API.
- Usar `Moq`, `NSubstitute`, o `FakeItEasy` para mocks.
- Usar `Bogus` para generación de datos de prueba.
- Usar `FluentAssertions` para assertions legibles.
- Ejecutar con `dotnet test --no-build --verbosity normal`.

### Seguridad
- Usar `DataProtection` API para cifrado de datos en reposo.
- Configurar authentication con `AddAuthentication` + `AddJwtBearer` o `AddCookie`.
- Usar `[Authorize]` con policies, no solo roles.
- Usar `AntiForgery` tokens en formularios.
- No serializar campos sensibles (usar `[JsonIgnore]`).
- Configurar HTTPS redirection y HSTS.
- Usar `Secret Manager` en desarrollo; Azure Key Vault, AWS Secrets Manager, o equivalente en producción.

### Verificación antes de cerrar tarea
```bash
dotnet format --verify-no-changes
dotnet build --no-restore --warnaserrors
dotnet test --no-build
dotnet list package --vulnerable
git diff --check
```

---
