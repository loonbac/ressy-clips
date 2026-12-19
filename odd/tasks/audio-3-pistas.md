# Separación de audio en 3 pistas: escritorio sin Discord, micrófono y Discord

## Specs
- S1: «ahora si necesito lo de separacion de audio, 3 pistas, audio del escritorio SIN DISCORD, Microfono Principal, Discord, si no hay discord abierto entonces se ignora la pista»
- S2: «si tenemos grabacion individual por audio, preguntale a la sesion de .nixos como lo resolvimos para obs o investiga tu mi carpeta .nixos para que veas la solucion que metimos en obs»

## Diseño medido (2026-12-19)
- Mapa de audio actual (PipeWire 1.6.12): sink físico `alsa_output.usb-MAONO...` (default), fuente
  física `alsa_input.usb-MAONO...`, streams `Stream/Output/Audio` con props
  `application.name=Equibop`, `application.process.binary=equibop`.
- La sesión peer de ~/.nixos confirmó: en OBS la separación de Discord es SOLO por el plugin
  `obs-pipewire-audio-capture` (`TargetName=equibop`), sin buses PipeWire reutilizables.
  `pear_twitch` no tiene loopback y `dolphin_stream` es remap de un solo binario.
- Mecanismo validado en vivo (nspike, sin tocar la salida del usuario):
  - Fan-out: `pw-link src:output_FL bus:playback_FL` enlaza un stream a un bus null-sink
    SIN quitar su enlace al sink físico (el usuario sigue oyendo).
  - Buses: `pw-cli create-node adapter '{ factory.name=support.null-audio-sink node.name=ressy_escritorio media.class=Audio/Sink object.linger=true audio.position=[FL FR] node.description=Ressy-Escritorio }'`.
  - Piezas: `pw-cli ls Node` ~8 ms, `pw-dump` ~26 ms (json con nodos+puertos), `pw-link -o` ~6 ms.
  - Un `pw-cli` persistente por stdin mantiene vivos los nodos (sin linger); al cerrar caen.
  - Enlace por id numérico de puerto y por nombre funcionan: `pw-link <portid> <portid>`
    y `pw-link src:output_FL bus:playback_FL`.
  - Monitor de un bus vacío entrega silencio continuo (pCM 8ch 48k). Un `pw-cat --record
    --target=0` con `node.always-process=true` no bloquea.
  - `ffmpeg` segmenta N monitores en paralelo: inputs pulse → `-map 0:a` a
    `seg-audio-escritorio-%05d.mka`, `-map 1:a` a `seg-audio-discord-%05d.mka`, etc.
- Decisión de enrutado (no invasiva, reversible): el daemon crea dos buses null-sink propios
  (`ressy_escritorio`, `ressy_discord`) y hace fan-out de cada `Stream/Output/Audio`:
  - Discord/Equibop (`application.name`/`process.binary` en {Equibop,equibop,Discord,discord,
    vesktop}) → `ressy_discord`.
  - Cualquier otro `Stream/Output/Audio` → `ressy_escritorio`.
  - No se cambia el default sink ni se corta la salida física (fan-out).
- Pistas del mp4: video + hasta 3 audio:
  - `Micrófono Principal`: fuente física del micrófono.
  - `Escritorio`: monitor de `ressy_escritorio`.
  - `Discord`: monitor de `ressy_discord`, incluida SOLO si hubo stream de Discord activo en
    la ventana pedida (`si no hay discord abierto entonces se ignora la pista`).
- Coste: un poll de `pw-dump` cada 2 s (~1,3 % de un núcleo en reposo); solo se ejecuta
  `pw-link` cuando falta un enlace. Objetivo de reposo del producto <2 %.

## Tasks
- T1 (S1,S2) Mapear audio y confirmar mecanismo con ~/.nixos — hecho (spike validado)
- T2 (S1) Router PipeWire (`internal/audio`): crear buses, enlazar streams por app, detectar
  Discord activo, exponer estado y limpiar al salir — pendiente
- T3 (S1) Captura de 3 pistas separadas por segmento en `internal/capture` — pendiente
- T4 (S1) Extracción al mp4 de video + 3 pistas con nombres; omitir Discord si no activo — pendiente
- T5 (S1) Cableado en `cmd/ressy-clips/main.go` y verificación en laptop — pendiente

## Log
- L1: «perfecto, funciona genial, ahora si necesito lo de separacion de audio, 3 pistas, audio del escritorio SIN DISCORD, Microfono Principal, Discord, si no hay discord abierto entonces se ignora la pista, trabaja»
- L2: «si tenemos grabacion individual por audio, preguntale a la sesion de .nixos como lo resolvimos para obs o investiga tu mi carpeta .nixos para que veas la solucion que metimos en obs»
- L3: Respuesta del peer ~/.nixos: OBS separa Discord solo con obs-pipewire-audio-capture
  (TargetName=equibop); sin buses reutilizables; ressy-clips debe crear buses propios.
- L4: Spike validado en nixos-pc: buses null-sink, fan-out por pw-link sin alterar la salida
  física, segmentación de N monitores por ffmpeg, detección de nodos por `pw-dump`.

## Contrato de implementación (validado en nixos-pc)
- Propiedades del stream de Discord (medidas): `application.name=Equibop`,
  `application.process.binary=equibop`, `media.class=Stream/Output/Audio`. Aceptar también
  `Discord`, `discord`, `vesktop`, `Vesktop` (case-insensitive en binary/name).
- Identificación de nodos/links SIEMPRE por `id` y `id` de puerto (`pw-link <portid> <portid>`),
  no por nombre: dos ventanas de Helium comparten `node.name=Helium`.
- `pw-dump -m -N` emite bloques JSON separados por una línea `[`; una baja llega como objeto con
  `info: null` y `id`. Usar eventos para altas/bajas y un poll de reconciliación lento.
- Buses: `ressy_escritorio` y `ressy_discord`, creados desde un `pw-cli` persistente (stdin),
  sin `linger`, para que desaparezcan al salir el daemon.
- PISTAS del clip (video + audio en orden):
  1. Escritorio  -> `ressy_escritorio.monitor`  título «Escritorio»
  2. Micrófono Principal -> fuente física del micro título «Micrófono Principal»
  3. Discord -> `ressy_discord.monitor` título «Discord» SOLO si hubo actividad de Discord
     en la ventana extraída; si no, se omite la pista.
- Segmentos por pista: `seg-audio-escritorio-%05d.mka`, `seg-audio-micro-%05d.mka`,
  `seg-audio-discord-%05d.mka` (extender `parseSegmentEntry` y `Segment`).
- Extracción por remux con `-c:a aac` por pista y `-metadata:s:a:N title=...`.
- El comportamiento anterior (una pista mezclada monitor+micro) queda como modo por defecto o se
  sustituye según lo pedido: el usuario pidió 3 pistas separadas.
- L5: Implementado y verificado en nixos-laptop (go vet, go test ./..., race en
  internal/audio y internal/clips). Integración real con PipeWire en nixos-pc:
  el router crea los buses, enlaza Equibop→ressy_discord y el resto→ressy_escritorio,
  no toca la salida física, detecta actividad de Discord y al parar no deja nodos.
- L6: Slice boundary: 4 commits en la rama feat/audio-3-pistas — (1) internal/audio
  (router+buses), (2) internal/capture (pistas segmentadas), (3) internal/clips + cmd
  (mp4 3 pistas y cableado), (4) documento. El total (~1341 líneas) va en un solo PR:
  las piezas se necesitan entre sí para que el clip salga con pistas.
