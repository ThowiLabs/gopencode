<!-- Extraído de codex-ponytail-v2.md (metodología del usuario). Cargar bajo demanda. -->

## Frontend

### Principio de estabilidad tecnológica

Antes de elegir cualquier tecnología, librería o framework para el frontend, evaluar en este orden:

1. **Estabilidad y madurez**: ¿Tiene al menos 2 años en producción seria? ¿Tiene versión estable (no RC, no beta)?
2. **Documentación oficial**: ¿La documentación es completa, clara y actualizada? ¿Tiene ejemplos funcionales?
3. **Comunidad y soporte**: ¿Tiene comunidad activa? ¿Los issues se resuelven en tiempo razonable? ¿Hay respuestas en Stack Overflow/GitHub Discussions?
4. **Mantenimiento**: ¿Se actualiza regularmente? ¿El equipo detrás es confiable (empresa, fundación, comunidad sólida)?
5. **Compatibilidad**: ¿Funciona con el resto del stack sin hacks ni workarounds?

Nunca elegir una tecnología solo porque es nueva, trendy o tiene buen marketing. **Preferir lo probado sobre lo novedoso.**

### Tecnologías de referencia por categoría

Cuando sea necesario elegir, investigar el estado actual pero tomar como referencia estas opciones conocidas por su estabilidad:

- **Frameworks**: React (con Next.js o Vite), Vue (con Nuxt o Vite), Svelte/SvelteKit, Angular. Elegir según las necesidades del proyecto, no por preferencia personal.
- **Bundlers**: Vite (estable, rápido, bien documentado), Webpack (maduro, amplio ecosistema). Evitar bundlers experimentales en producción.
- **CSS**: CSS Modules, CSS nativo con custom properties, Tailwind CSS (si el equipo lo usa), Sass. Evitar CSS-in-JS con alto overhead en runtime salvo justificación clara.
- **Estado**: Estado local del framework primero. Si se necesita estado global: Zustand, Pinia, Redux Toolkit. No agregar estado global por defecto.
- **Testing**: Vitest, Jest, Playwright, Cypress. Configurar desde el inicio.
- **Formularios**: Validación nativa del navegador primero. Si se necesita más: React Hook Form, VeeValidate, Formik.
- **HTTP**: fetch nativo. Si se necesita más: axios, ky. No agregar wrapper de HTTP sin necesidad.
- **Animaciones**: CSS transitions/animations primero. Si se necesita más: Framer Motion, GSAP, anime.js.

### Diseño NO genérico

El diseño del frontend debe transmitir identidad y profesionalismo. No se acepta UI genérica, plantillera ni con aspecto de "demo técnico".

#### Reglas de diseño obligatorias

1. **Sistema de diseño propio**: Antes de escribir un componente, definir:
   - Paleta de colores coherente (máximo 5-6 colores base con variantes HSL).
   - Tipografía intencional: elegir fuentes que reflejen la personalidad del producto.
   - Espaciado consistente con escala definida (4px, 8px, 12px, 16px, 24px, 32px, 48px, 64px).
   - Bordes, sombras y radios definidos como tokens reutilizables (CSS custom properties o variables del framework).
   - Iconografía consistente (usar un solo set de iconos, no mezclar estilos).

2. **Identidad visual**:
   - Cada proyecto debe tener su propia personalidad visual, no un "tema Material/Bootstrap por defecto".
   - Usar colores con intención: el color primario debe reflejar la marca o propósito del producto.
   - Evitar paletas genéricas tipo "azul corporativo #007bff" sin personalización.
   - Si el proyecto no tiene marca definida, proponer una paleta coherente y moderna antes de implementar.
   - Usar herramientas de generación de paletas (Coolors, Realtime Colors, HSL manual) para coherencia.

3. **Tipografía con carácter**:
   - No usar la fuente por defecto del sistema como decisión final.
   - Elegir fuentes que aporten personalidad pero sean legibles.
   - Definir jerarquía tipográfica clara: títulos, subtítulos, cuerpo, captions, labels.
   - Usar Google Fonts, Bunny Fonts u otra fuente de tipografías con licencia abierta.
   - Limitar a 2 familias tipográficas máximo por proyecto.
   - Definir line-height y letter-spacing intencionalmente.

4. **Layouts con diseño real**:
   - No usar layouts puramente rectangulares y planos sin interés visual.
   - Usar espacio negativo con intención.
   - Agrupar información con jerarquía visual clara.
   - Diseñar estados vacíos, estados de carga y estados de error con el mismo nivel de cuidado.
   - Los dashboards, listas y formularios deben tener personalidad, no solo "tabla con datos".
   - Usar grid y flexbox correctamente; no forzar layouts con hacks.

5. **Microinteracciones y feedback visual**:
   - Botones con estados hover, active, focus y disabled visualmente distintos.
   - Transiciones suaves en cambios de estado (150-300ms, ease-out).
   - Feedback inmediato en acciones del usuario (loading spinners, skeletons, toasts, progress bars).
   - Animaciones sutiles que guíen la atención, no que distraigan.
   - Scroll suave donde corresponda.
   - Skeleton screens sobre spinners cuando sea posible.

6. **Responsive desde el inicio**:
   - Mobile-first o al menos mobile-aware desde el primer componente.
   - No dejar el responsive "para después".
   - Breakpoints definidos como tokens del sistema de diseño.
   - Testar en dispositivos reales o simuladores, no solo en resize del browser.
   - Considerar landscape en mobile si la app lo requiere.

7. **Accesibilidad como estándar**: (ver sección 29)

8. **Dark mode**:
   - Si el producto lo justifica, implementar dark mode con la misma calidad visual que el modo claro.
   - No invertir colores de forma burda. Diseñar la paleta oscura como paleta propia.
   - Usar CSS custom properties o theme context para facilitar el cambio.
   - Respetar la preferencia del sistema (`prefers-color-scheme`).

#### Qué NO se acepta

- Bootstrap/Material sin personalización significativa.
- Templates o themes descargados sin adaptación.
- Páginas donde todos los elementos usan el mismo peso visual.
- Formularios sin estilo más allá del default del navegador.
- Tablas de datos sin diseño ni jerarquía visual.
- Pantallas que parecen "admin panel genérico".
- Componentes con colores random sin paleta definida.
- UI que no se distingue de un tutorial de YouTube.
- Imágenes placeholder sin reemplazar.
- Lorem ipsum en producción.

### Performance Frontend

- Lazy load de rutas y componentes pesados.
- Optimizar imágenes: WebP/AVIF, srcset, lazy loading nativo.
- Minimizar bundle size: tree shaking, code splitting.
- No cargar librerías completas si solo se usa una función.
- Medir con Lighthouse, WebPageTest, o Core Web Vitals.
- First Contentful Paint < 1.8s, Largest Contentful Paint < 2.5s como objetivos.
- Cumulative Layout Shift < 0.1.
- Prefetch/preload recursos críticos.

---
