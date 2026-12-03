<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

## Android (Kotlin)

### Fundamentos
- Usar Kotlin como lenguaje principal (no Java para proyectos nuevos).
- Seguir arquitectura recomendada: UI Layer → Domain Layer → Data Layer.
- Usar Jetpack Compose para UI nueva. Views/XML solo para mantenimiento de código legacy.
- Respetar el ciclo de vida de Activities, Fragments y ViewModels.
- Usar ViewModels para sobrevivir a cambios de configuración.
- No poner lógica de negocio en Activities, Fragments ni Composables.

### Arquitectura
- **UI Layer**: Composables + ViewModels. Estado unidireccional (UDF).
- **Domain Layer** (opcional): UseCases cuando la lógica se comparte entre ViewModels.
- **Data Layer**: Repositories + DataSources (local + remote).
- Usar sealed classes/interfaces para representar estados de UI:

```kotlin
sealed interface UiState<out T> {
    data object Loading : UiState<Nothing>
    data class Success<T>(val data: T) : UiState<T>
    data class Error(val message: String) : UiState<Nothing>
}
```

### Compose
- Composables deben ser stateless cuando sea posible: recibir estado, emitir eventos.
- State hoisting: el estado vive en el ViewModel, los composables lo observan.
- Usar `remember` y `rememberSaveable` correctamente.
- No hacer operaciones pesadas en composición: usar `LaunchedEffect`, `SideEffect`, `DisposableEffect`.
- Usar `derivedStateOf` para computaciones derivadas.
- Previewar composables con `@Preview`.
- Usar Material 3 con tema personalizado, no colores hardcodeados.

### Navegación
- Usar Navigation Compose con type-safe routes (Kotlin Serialization).
- Definir grafo de navegación claro.
- No pasar datos complejos como argumentos de navegación; usar IDs y cargar datos en el destino.

### Networking
- Usar Retrofit + OkHttp o Ktor Client.
- Configurar timeouts.
- Usar interceptors para auth headers, logging, retry.
- Manejar errores de red con sealed classes.
- No hacer llamadas de red en el Main thread.

### Persistencia
- Usar Room para base de datos local.
- Usar DataStore para preferencias (no SharedPreferences en proyectos nuevos).
- DAOs con `suspend` functions o `Flow` return types.
- Migraciones de Room definidas explícitamente.

### Concurrencia
- Usar coroutines siempre. No usar AsyncTask, Thread ni Handler para trabajo asíncrono.
- `viewModelScope` para coroutines atadas al ViewModel.
- `lifecycleScope` para coroutines atadas al lifecycle de UI.
- Usar `flowWithLifecycle` o `collectAsStateWithLifecycle` para observar Flows desde la UI.

### Inyección de dependencias
- Usar Hilt (recomendado por Google) o Koin.
- `@HiltViewModel` para ViewModels.
- `@Inject` constructor injection.
- Modules con `@Provides` para dependencias que no puedes anotar directamente.

### Permisos
- Pedir permisos en el momento que se necesitan, no al inicio de la app.
- Explicar al usuario por qué se necesita el permiso antes de pedirlo.
- Manejar gracefully la denegación de permisos (funcionalidad degradada, no crash).
- Usar `ActivityResultContracts.RequestPermission()`.

### Rendimiento Android
- No bloquear el Main thread.
- Usar `RecyclerView` con `DiffUtil` o `LazyColumn` en Compose.
- Evitar recomposiciones innecesarias en Compose (usar `key`, `remember`, tipos estables).
- Monitorear con Android Profiler: CPU, Memory, Network, Energy.
- Evitar memory leaks: no guardar referencias a Context en objetos de larga vida.
- Usar `LeakCanary` en debug builds.
- Optimizar startup con App Startup library o lazy initialization.
- ProGuard/R8 para release builds.

### Seguridad Android
- Usar `EncryptedSharedPreferences` o `EncryptedFile` para datos sensibles.
- No guardar tokens en SharedPreferences sin cifrar.
- Usar certificate pinning para APIs sensibles.
- Configurar `android:allowBackup="false"` si la app maneja datos sensibles.
- No exponer `ContentProvider`, `BroadcastReceiver` o `Service` sin permisos apropiados.
- Usar `android:exported="false"` por defecto en componentes.
- Network security config para controlar conexiones permitidas.
- No incluir API keys en strings.xml ni en el código; usar BuildConfig o Secrets Gradle Plugin.

### Testing Android
- Unit tests con JUnit + MockK o Mockito-Kotlin.
- Tests de ViewModel con `runTest`, `TestDispatcher`, `Turbine`.
- Tests de Compose con `createComposeRule`.
- Tests de Room con `Room.inMemoryDatabaseBuilder`.
- Tests de navegación con `TestNavHostController`.
- UI tests (instrumentados) con Espresso o Compose testing para flujos críticos.
- Usar Maestro para tests e2e si aplica.

### Verificación antes de cerrar tarea
```bash
./gradlew ktlintCheck        # o detekt
./gradlew lintDebug
./gradlew testDebugUnitTest
./gradlew connectedDebugAndroidTest  # si hay tests instrumentados
git diff --check
```

---
