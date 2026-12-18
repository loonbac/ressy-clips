# ressy-clips — definición de producto

Estado: definición v1 decidida (2026-12-18). Este documento manda sobre el stack:
si una implementación contradice una sección aquí, o se cambia este documento o
se cambia la implementación.

## 1. Qué es

Un daemon residente, **sin UI**, que escucha el micrófono y saca clips de lo que
está pasando, solo con la voz. El usuario dice el nombre y la orden, por ejemplo:

- «Ressy, saca un clip» → clip de **30 segundos** (duración por defecto)
- «Ressy, clipea esto» → clip de 30 segundos
- «Ressy, clipea 30 segundos», «…40 segundos», «…1 minuto» → esa duración

«Otras variantes» son órdenes equivalentes con el mismo significado; se
soportan como sinónimos de la misma intención, no como comandos distintos.

La ventana del clip **termina cuando termina la orden hablada**: un clip de 30 s
pedido con «clipea esto» contiene los 30 s anteriores al fin de la frase,
incluido el instante que provocó la orden. El pre/post-roll exacto es un ajuste
de configuración, no una decisión de código.

El resultado es un archivo local (por defecto en `~/Videos/Ressy-Clips/` con
marca de fecha, ruta configurable). Opcionalmente se sube a Google Drive con
rclone configurado manualmente por el usuario fuera del programa y, tras
verificarse, el local se borra. El programa no se conecta directamente a
Google ni trae credenciales: sin remoto configurado no hay subida. La ruta de
voz nunca usa red.

## 2. Requisito dominante: consumir poquísimo

«Sistema de clips que consuma poquísimo, completamente optimizado» no es un
deseo, es el criterio de aceptación. Un daemon de clips que graba en continuo
solo es viable si el coste en reposo es casi nulo y el clip no se recodifica al
pedirlo. Objetivos medibles de v1 (a medir en el laptop, no a declarar):

| Medida | Objetivo v1 |
| :--- | :--- |
| CPU en reposo (esperando la orden) | < 2 % de un núcleo |
| RAM residente del daemon | < 150 MB, sin frames crudos retenidos en RAM |
| De fin de la frase al archivo de clip | < 2 s (remux, sin recodificar) |
| Duración del clip resultante | la pedida ± 1 s |
| Red en la ruta de voz | ninguna: wake-word y transcripción locales |

La optimización es estructural, en tres piezas:

1. **Voz en dos etapas.** Siempre activo solo un detector de wake-word barato
   (modelo ONNX pequeño sobre audio remuestreado). La transcripción —la parte
   cara— corre únicamente durante los pocos segundos siguientes a «Ressy…». Una
   frase sin wake-word no se transcribe ni se procesa.
2. **Captura por segmentos, no en RAM.** La fuente a clipear se captura en
   continuo y se escribe por segmentos cortos (p. ej. 5 s) en disco temporal,
   borrando los viejos. La retención es la duración máxima de clip permitida
   (configurable, p. ej. 5 min). Nunca se acumulan frames sin comprimir.
3. **Encode continuo con hardware; clip por remux.** Si hay encoder HW
   (VAAPI en Intel/AMD, NVENC en NVIDIA), los segmentos se escriben ya
   codificados y sacar un clip es concatenar/copiar los segmentos que cubren la
   ventana (**stream copy**: la orden no recodifica nada). Sin encoder HW se
   degrada a captura proxy de menor coste y se avisa en el log; nunca se finge
   un modo rápido que no existe.

## 3. Stack decidido: Go, daemon headless

Decisión: **Go** para el daemon, sin capa de UI. Evaluación frente a las
alternativas que se barajaron:

| Candidata | Agentes programan rápido | Consumo residente | Madurez / ecosistema | Veredicto |
| :--- | :--- | :--- | :--- | :--- |
| **Go** | Lo más rápido para agentes hoy: compilación en segundos, lenguaje simple, goroutines para el pipeline captura→wake→transcripción→clip | Runtime + GC residentes: decenas de MB en un daemon siempre encendido; los costes dominantes (inferencia ONNX, encoder HW) son del modelo y de ffmpeg, no del lenguaje | Binario único; wake-word/transcripción vía ONNX y procesos externos (p. ej. whisper) sin cgo pesado de media; la captura por segmentos orquesta ffmpeg, que es igual de rápida la lance Go o Rust | **Elegida para v1** |
| Rust | Compila más lento y el borrow checker fricciona en los bucles de corrección de agentes | Huella mínima, cero GC: la mejor en absoluto, pero por un margen (decenas de MB, fracciones de CPU) que no decide el objetivo de §2 | Ecosistema nativo cpal/pipewire/ort sólido; era la elegida apoyándose en reutilizar `ressy-voiceagent`, que está **deprecado y sin terminar** (confirmado por su autor, 2026-12-18): no hay nada vivo que reutilizar | Descartada en v1 sin esa reutilización. Disparador de revisión: que las mediciones de §2 fallen por el runtime de Go, o que la captura necesite integración PipeWire nativa cero-copia que un subproceso no dé |
| Rune (Anomaly) | Diseñado para agentes (render headless a PNG y árbol), pero a otra capa | — | Framework de **UI** GPU en Rust, pre-release por `rev` de `dev` | Descartada por capa: ressy-clips no tiene UI; cargar un renderer sería coste sin uso. Revisitar solo si aparece una UI |
| Blood (Anomaly) | Lenguaje nuevo: cero datos de entrenamiento en los agentes | Promete cero `unsafe` y binarios rápidos | Al 2026-12-18 su README aún anuncia el compilador «para la próxima semana»; solo hay 5 CLI en vivo, sin toolchain instalable desde el repo | Descartada en v1 por inmadura. Disparador de revisión: compilador publicado + spike que replique wake-word y captura por segmentos, medido contra esta v1 |

Rune no compite con Go ni con Rust: es una capa de presentación sobre Rust. La
pregunta real era Go o Rust como lenguaje del daemon. Sin reutilización
posible, pesan dos hechos: (1) los agentes llegan a v1 mucho antes en Go
(compilación y corrección de errores en segundos frente a minutos), y
(2) el objetivo «poquísimo» se gana o se pierde en el diseño de §2 — wake-word
gated, segmentos con encoder HW, clip por remux — no en el runtime: la
inferencia y ffmpeg consumen lo mismo escritos desde Go que desde Rust. Rust
quedó descartado por velocidad de entrega de agentes, no por lento.

La decisión se reabre con datos, no con gustos: si al medir el daemon v1 los
objetivos de §2 fallan por RSS/CPU del runtime Go, el núcleo caliente
(captura + wake-word) se reescribe en Rust tras esa medición, con números.

Notas de plataforma: Linux primero, PipeWire como fuente de captura (audio del
sistema, micrófono y, si la fuente incluye video, Portals/`wlr-screencopy` en
Wayland). Compilar y verificar siempre en nixos-laptop (regla global del
proyecto).

## 4. Alcance v1

Dentro:

- Wake-word «Ressy» siempre activo con coste casi nulo (§2.1).
- Gramática de órdenes temporales en español: duración por defecto 30 s;
  «30/40 segundos», «1 minuto» y equivalentes en palabras o dígitos, parsedos
  desde la transcripción local. Tope de duración configurable (p. ej. ≤ 5 min)
  para acotar la retención.
- Captura continua por segmentos de la fuente configurada con retención
  acotada y borrado de segmentos viejos, a **1080p60** (1920×1080 a 60 fps)
  en la salida landscape detectada o configurada. Bajar los fps para ahorrar
  no es un modo de esta v1: a 60 fps el coste extra medido es pequeño (el
  gasto está en leer el framebuffer, no en codificar).
- Clip por remux de segmentos al terminar la frase (< 2 s), con marca de fecha.
- Feedback sin UI: al detectar la orden, notificación del sistema inmediata
  (sin sonido); al completar el proceso (clip guardado), un solo sonido con
  cola de decaimiento y margen final. Si la extracción falla, solo
  notificación de error. Desactivable con `-no-feedback`.
- Fallos nombrados, nunca silenciosos: sin fuente de captura, sin encoder HW,
  orden ininteligible o duración fuera de rango → error claro en el log y con
  sonido corto configurable; jamás un clip vacío presentado como éxito.
- Sin wake-word no hay clip ni transcripción.

Fuera (no v1, no medio implementar):

- UI o panel de cualquier clase.
- Publicación a plataformas, cuentas o ediciones (títulos, recortes finos,
  subtítulos quemados).
- Clips de sesiones pasadas: la ventana solo cubre lo retenido en el buffer
  continuo. Pedir más que la retención es un error nombrado (§5).
- Wake-words/frases en otros idiomas: la gramática v1 es español.

## 5. Supuestos abiertos (confirmar antes de código de captura)

1. **Fuente del clip.** Se asume que el clip es de la actividad en pantalla
   (juego/stream/escritorio) con su audio y el micrófono. Si la fuente fuera
   solo audio (p. ej. una reunión), el mismo diseño vale: cambia la fuente de
   segmentos, no el daemon. Lo que no vale es un clip «solo de mi voz» sin
   avisar: eso sería otro producto. Confirmar la fuente v1 es el primer paso de
   implementación.
2. **Variantes exactas.** «Saca un clip», «clipea esto» y duraciones habladas
   son el núcleo; la lista de sinónimos se amplía con el uso, en un solo sitio
   del código.
3. **Retención y tope.** Duración máxima de clip y minutos retenidos:
   valores por defecto arriba, ajustables por configuración.

## 6. Criterios de aceptación de v1

1. Con la fuente corriendo, «Ressy, saca un clip» produce un archivo de
   30 s ± 1 s terminado < 2 s después de la frase, sin recodificar.
2. «Ressy, clipea 40 segundos» y «…1 minuto» producen 40 s y 60 s ± 1 s.
3. Una conversación sin «Ressy» no genera clips ni transcripciones.
4. Reposo medido cumple la tabla de §2 en el laptop (CPU/RAM), sin red en la
   ruta de voz.
5. Pedir una ventana anterior a lo retenido, o una duración sobre el tope,
   falla con error nombrado y no deja archivos a medias.
6. Sin encoder HW el sistema avisa y degrada según §2.3; con encoder HW no
   aparece ese aviso.
