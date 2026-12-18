ressy-clips: daemon Go headless que saca clips por voz, captura por segmentos con NVENC en la RTX 3060 y extracción por remux. Definición: PRODUCT.md.

## Specs
- S1: «exacto lo que quiero es un sistema de clips que consuma POQUISIMO osea este COMPLETAMENTE OPTIMIZADO que saque clips, osea yo le hablo al micro dicindo Ressy saca clip, o ressy clipea esto, u otras variantes»
- S2: «el programa saca un clip de 30 segundos por defecto, tambien podria dcir ressy clipea 30 segundos o clipea 40 segundos o clipea 1 minuto y asi todo con la voz»
- S3: «Backend / API» y «no tendra ui»
- S4: «agentes y rendimiento»
- S5: «tenemos una grafica rtx 3060 potente para hacer las grabaciones de toda la pantalla»
- S6: «quiero que sea lo mas eficiente posible esta herramienta»

## Tasks
- T1 (S5,S6) Spike captura GPU en nixos-pc: medir kmsgrab/x11grab + NVENC y elegir backend — inline, sin commit (evidencia)
- T2 (S1,S3,S5,S6) Scaffold Go + config + captura por segmentos NVENC con retención acotada — inline
- T3 (S2,S6) Gramática de órdenes/duraciones + extractor de clip por remux — inline
- T4 (S1,S2,S6) Voz: gate por actividad + ASR local por subproceso, solo tras habla detectada — inline
- T5 (S1,S2,S6) Daemon completo + smoke/métricas de reposo en el hardware real — inline

## Log
- L1: «necesito que crees un repo en github con este nombre, que sea publico este repo y pasame la plantilla de agents md de mi hom» → «vamos a crear un product.md para crear la app» → «exacto lo que quiero es un sistema de clips que consuma POQUISIMO osea este COMPLETAMENTE OPTIMIZADO que saque clips, osea yo le hablo al micro dicindo Ressy saca clip, o ressy clipea esto, u otras variantes, y el programa saca un clip de 30 segundos por defecto, tambien podria dcir ressy clipea 30 segundos o clipea 40 segundos o clipea 1 minuto y asi todo con la voz» → «tenemos una grafica rtx 3060 potente para hacer las grabaciones de toda la pantalla, podemos continuar, quiero que sea lo mas eficiente posible esta herramienta»
- L2: Corrección del usuario: «ressy voiceagent esta deprecado, nunca lo termine y no pienso seguir con ese producto» — la decisión Rust de PRODUCT.md se apoyaba en reutilizarlo; corregida a Go en PR #4.
- L3: T1 medido en nixos-pc (RTX 3060, niri/Wayland): kmsgrab localiza el plano 1920×1080 pero exige CAP_SYS_ADMIN («No handle set on framebuffer»); x11grab no está en el ffmpeg del sistema; GStreamer no trae nvh264enc en Nix. Vía válida: wf-recorder (wlr-screencopy) con h264_nvenc por pipe:1 a un ffmpeg segmentador (stream copy de video + AAC de monitor/micrófono). 8 s de escritorio: ~20 % de un núcleo en wf-recorder, 8 % de encoder GPU. Segmentos de 5 s cortando (primero de 8,4 s por timestamps del pipeline), con gop=30 forzado en la implementación.
- L4: Slice boundary — T2+T3+T4 suman 1129 líneas en 3 commits; al publicar se elige forma de PRs encadenadas por commit (captura → gramática/clips → voz/daemon) en vez de un PR único.
- L5: T5 verificado (build y tests solo en nixos-laptop; smoke en nixos-pc con binario estático copiado): clip real 1920×1080@60 h264+aac de 4,97 s desde segmentos NVENC (RTX 3060, DP-2). Muestreo: daemon 6,8 MB RSS/0,7 % CPU, ffmpeg 46 MB/5,8 %, wf-recorder 497 MB RSS/17,7 %, encoder GPU 4 %. El objetivo de reposo de PRODUCT.md §2 (<2 % de un núcleo) NO se cumple aún con wf-recorder: la palanca siguiente es kmsgrab cero-copia a CUDA, que exige CAP_SYS_ADMIN. Sin ejercitar: voz real micrófono→whisper (no hay whisper/modelo en nixos-pc todavía) y poda por retención >5 min (corrida de ~10 s; la lógica de línea de tiempo tras podar sí tiene prueba unitaria).
- L6: Voz real grabada (MAONO, 6 órdenes): whisper base transcribe «Reci, clipe a esto» ×2, «Reci, saca un clipe», «Reci, clipe a 40 segundos», «Reci, clipe a 1 minuto», «Reci, clipe a esto» — todas interpretables por la gramática. Hallazgo medido: el RMS de voz real es ~0,01/frame (p90=0,011) y el umbral absoluto del segmentador era 0,02 → simulación sobre la grabación: 0 enunciados. Whisper sí transcribe (robusto a volumen bajo); el gate no. Corregido a suelo 0,004/0,0025 adaptativo (PR #13): la simulación detecta los 6 enunciados en sus tiempos. Whisper traído vía Nix desde la caché (whisper-cpp 1.9.5) y modelo ggml-base-q5_1.bin en ~/.local/share/ressy-clips/models (sha256 422f1ae4…). Las voces TTS sintéticas no pronunciaban el nombre de forma reconocible; la voz real sí.
- L7: «se que dije que quiero que esto sea lo mas eficiente posible y lo sigo queriendo asi, pero ahora quiero tambien que la grabacion sea a 60fps 1080p» — los clips ya salían 1920×1080 a 60 fps (avg ~59,7). Medido en escritorio: 60 fps ≈21 % de un núcleo y 457 MB RSS de wf-recorder; 30 fps ≈17 % (el coste está en leer el framebuffer, no en codificar); sin dmabuf no mejora. Se mantiene 60 fps como requisito y la salida landscape se autodetecta vía niri en vez de depender de -output.
- L8: «al detectar la frase mande una notificacion al sistema inmediatamente y que tambien haga sonar un indicativo que saco clip» — feedback inmediato al detectar (notificación + tono), segundo aviso al guardar y tono de error si falla.
