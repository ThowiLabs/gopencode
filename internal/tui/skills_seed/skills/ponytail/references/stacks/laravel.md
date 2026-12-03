<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

## Laravel / PHP

### Fundamentos
- Respetar estructura Laravel.
- Usar migraciones, requests, policies y services cuando aporten valor.
- No meter lógica pesada en controllers.
- Validar requests con Form Requests.
- Proteger rutas con middleware de auth y gates/policies.
- Usar `.env` correctamente.
- No exponer stack traces en producción (`APP_DEBUG=false`).

### Arquitectura Laravel
- Controllers: delgados, solo coordinan.
- Form Requests: validación.
- Services: lógica de negocio.
- Repositories: solo si la persistencia es compleja o necesita abstracción.
- Events/Listeners: para desacoplar side effects.
- Jobs: para tareas pesadas o asíncronas.
- Notifications: para comunicación con el usuario.
- Policies: para autorización.

### Eloquent
- Usar scopes para queries reutilizables.
- Usar eager loading (`with()`) para evitar N+1.
- No usar `all()` en producción; siempre paginar o limitar.
- Usar `chunk()` o `lazy()` para procesar grandes volúmenes.
- Definir `$fillable` o `$guarded` en modelos (protección contra mass assignment).
- Usar casts para tipos.

### Seguridad Laravel
- Usar `Hash::make()` para passwords (bcrypt por defecto).
- Usar `@csrf` en formularios.
- Usar `Gate` y `Policy` para autorización.
- Sanitizar output con `{{ }}` (escapa HTML automáticamente).
- No usar `{!! !!}` sin sanitización previa.
- Configurar CORS con `config/cors.php`.
- Rate limiting con `throttle` middleware.
- Usar Sanctum o Passport para autenticación de API.

### Testing Laravel
- Usar PHPUnit o Pest.
- Tests de feature con `$this->get()`, `$this->post()`, etc.
- Tests unitarios para services y lógica de negocio.
- Usar factories y seeders para datos de prueba.
- Usar `RefreshDatabase` trait en tests que necesitan base de datos.
- Assertions de respuesta: `assertStatus()`, `assertJson()`, `assertRedirect()`.
- Ejecutar con `php artisan test` o `./vendor/bin/pest`.

### Verificación antes de cerrar tarea
```bash
./vendor/bin/pint --test      # formatting
php artisan test
composer audit
git diff --check
```

---
