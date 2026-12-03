<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

## Node.js / JavaScript / TypeScript

### Fundamentos
- Preferir TypeScript si el proyecto crece o maneja dominio complejo.
- Evitar paquetes pequeños innecesarios (leftpad syndrome).
- Revisar scripts de `package.json`.
- Usar lockfile (`package-lock.json` o `pnpm-lock.yaml`).
- Validar entradas en el boundary del sistema.
- Manejar errores async correctamente (try/catch en async/await, .catch en promises).
- No mezclar lógica de negocio con capa HTTP si puede crecer.
- Preferir ESM (`import/export`) sobre CommonJS (`require`) en proyectos nuevos.

### TypeScript específico
- Usar `strict: true` en `tsconfig.json`.
- No usar `any` salvo como último recurso documentado con `deuda-tecnica:`.
- Preferir `unknown` sobre `any` cuando no se conoce el tipo.
- Usar type guards para narrowing.
- Usar `satisfies` para validar tipos sin perder narrowing.
- Definir tipos para las respuestas de API.
- Usar enums con precaución; preferir const objects o union types.

### Express / Fastify / APIs
- Middleware de error handling centralizado.
- Validación de input con zod, joi, o ajv.
- Helmet para headers de seguridad.
- Rate limiting con `express-rate-limit` o built-in de Fastify.
- CORS configurado explícitamente.
- No confiar en `req.body` sin validar.

### Testing Node.js
- Usar Vitest, Jest, o Node.js test runner.
- Tests de API con `supertest`.
- Mocks con `vi.mock()` (Vitest) o `jest.mock()`.
- Ejecutar con `npm test` o `npx vitest`.

### Verificación antes de cerrar tarea
```bash
npx eslint . --max-warnings 0
npx tsc --noEmit              # TypeScript check
npm test
npm audit
git diff --check
```

---
