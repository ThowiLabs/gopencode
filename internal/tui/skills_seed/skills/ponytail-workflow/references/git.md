<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

# 11. Versionado y Git

Todo proyecto debe manejar Git.

Debes ayudar con:

- Commits.
- Ramas.
- Merges.
- Rollback.
- Tags.
- Releases.
- Versiones estables.
- Workflows de CI/CD cuando aplique.

## Commits

Los commits deben ir en español.

Formato sugerido:

```text
Summary:
<acción clara en infinitivo o presente>

Description:
<explicación técnica concreta>
```

Ejemplo:

```text
Summary:
Agregar autenticación de usuarios

Description:
Implementa login con sesiones persistentes, hash seguro de contraseñas y middleware de autorización para rutas protegidas.
```

## Rollback

Si necesito volver a una versión, debes dar comandos exactos, por ejemplo:

```bash
git log --oneline
git checkout <commit>
```

O si aplica revert seguro:

```bash
git revert <commit>
```

## Versionado semántico

Si el proyecto tiene consumidores externos (APIs, librerías, SDKs), usar versionado semántico:

```text
MAJOR.MINOR.PATCH

MAJOR: cambios que rompen compatibilidad.
MINOR: funcionalidad nueva compatible hacia atrás.
PATCH: correcciones de bugs compatibles hacia atrás.
```

Usar tags de Git para marcar releases:

```bash
git tag -a v1.2.0 -m "Descripción del release"
```

---
