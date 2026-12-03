<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

## Kotlin Multiplatform (KMP)

### Fundamentos
- Usar Kotlin Multiplatform para compartir lógica de negocio entre plataformas (Android, iOS, Desktop, Web).
- La capa compartida (`commonMain`) contiene: modelos, lógica de negocio, validaciones, networking, serialización.
- La capa específica de plataforma (`androidMain`, `iosMain`, etc.) contiene: UI, acceso a APIs del sistema, integraciones nativas.
- Usar `expect/actual` solo cuando sea estrictamente necesario. Preferir abstracciones en `commonMain` con inyección de dependencias.
- Seguir convenciones de Kotlin: `camelCase` para funciones y propiedades, `PascalCase` para clases.

### Serialización
- Usar `kotlinx.serialization` para serialización/deserialización multiplataforma.
- No usar Gson ni Jackson en código compartido (son solo JVM).
- Definir modelos con `@Serializable` y mantenerlos en `commonMain`.

### Networking
- Usar Ktor Client para HTTP multiplataforma.
- Configurar engine específico por plataforma (OkHttp en Android, Darwin en iOS, CIO para server).
- Configurar timeouts en el cliente.
- Usar `ContentNegotiation` con `kotlinx.serialization`.
- Manejar errores de red con tipos Result o sealed classes.

### Concurrencia
- Usar coroutines (`suspend`, `Flow`, `StateFlow`, `SharedFlow`).
- No usar `GlobalScope`. Crear scopes con ciclo de vida definido.
- Usar `Dispatchers.IO` para operaciones de I/O, `Dispatchers.Default` para cómputo, `Dispatchers.Main` solo para UI.
- Manejar cancelación con `isActive` y `ensureActive()`.
- En KMP, las coroutines funcionan en todas las plataformas; no necesitas platform-specific threading.

### Persistencia
- Usar SQLDelight para base de datos multiplataforma (type-safe, SQL real).
- Usar DataStore o equivalente para preferencias key-value.
- No usar Room en código compartido (es solo Android).

### Inyección de dependencias
- Usar Koin o Kodein para DI multiplataforma.
- No usar Dagger/Hilt en código compartido (son solo JVM/Android).
- Definir módulos de DI en `commonMain` con implementaciones específicas por plataforma.

### Testing
- Tests unitarios en `commonTest` con `kotlin.test`.
- Usar `runTest` para tests de coroutines.
- Usar `Turbine` para tests de Flows.
- Tests de plataforma específica en `androidTest`, `iosTest`, etc.
- Usar fakes sobre mocks cuando sea posible en código compartido.

### Estructura de proyecto KMP
```text
shared/
├── commonMain/        → Lógica compartida
│   └── kotlin/
├── commonTest/        → Tests compartidos
│   └── kotlin/
├── androidMain/       → Código Android-específico
│   └── kotlin/
├── iosMain/           → Código iOS-específico
│   └── kotlin/
└── build.gradle.kts
```

### Errores comunes en KMP
- No poner lógica de UI en `commonMain`.
- No asumir que todas las APIs de Kotlin/JVM están disponibles en todas las plataformas.
- No ignorar los targets iOS si el proyecto los necesitará eventualmente (es más difícil agregarlo después).
- No usar reflection en `commonMain` (no está disponible en todas las plataformas).

---
