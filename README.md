# ressy-clips

Daemon sin UI que graba la pantalla a **1080p60** en continuo (segmentos NVENC con retención acotada) y saca clips por voz: «Ressy, clipea esto» (30 s por defecto), «Ressy, clipea cuarenta segundos», «Ressy, clipea un minuto». Al detectar la orden avisa al instante (notificación del sistema); al guardar el clip suena un único indicativo. Definición completa: `PRODUCT.md`.

## Requisitos

- Linux con PipeWire y sesión Wayland (niri).
- `ffmpeg` con `h264_nvenc` (GPU NVIDIA) y `ffprobe`.
- `wf-recorder` y `whisper-cli`: vienen de Nix (ver abajo). Sin Nix, cualquier binario equivalente en el PATH.

## Puesta en marcha

1. **Modelo de whisper** (una vez, ~57 MB):

   ```sh
   mkdir -p ~/.local/share/ressy-clips/models
   curl -L -o ~/.local/share/ressy-clips/models/ggml-base-q5_1.bin \
     https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-base-q5_1.bin
   # sha256 esperado: 422f1ae452ade6f30a004d7e5c6a43195e4433bc370bf23fac9cc591f01a8898
   ```

2. **Compilar** (verificar siempre en nixos-laptop con la regla global del proyecto):

   ```sh
   CGO_ENABLED=0 go build -o ressy-clips ./cmd/ressy-clips
   ```

3. **Correr** (wf-recorder y whisper llegan por Nix; la salida landscape 1080p se autodetecta vía niri):

   ```sh
   nix shell nixpkgs#wf-recorder nixpkgs#whisper-cpp -c ./ressy-clips \
     -whisper-model ~/.local/share/ressy-clips/models/ggml-base-q5_1.bin
   ```

   Los clips quedan en `~/Videos/ressy-clips/`; los segmentos se podan solos tras 5 min. `-no-feedback` apaga notificación y sonido; `-h` lista el resto de flags (fps, bitrate, retención, fuentes de audio).

## Backend eficiente: kmsgrab cero-copia

Con `-backend kmsgrab` ffmpeg captura el DRM y lo pasa a CUDA sin copiar por CPU (NVENC directo), sin wf-recorder de por medio. Requiere la capability `CAP_SYS_ADMIN` en el binario de ffmpeg (kmsgrab no puede obtener handles del framebuffer sin ella). Una sola vez, con tu contraseña:

```sh
cp -L "$(which ffmpeg)" ~/.local/bin/ffmpeg-kmsgrab
sudo setcap cap_sys_admin+ep ~/.local/bin/ffmpeg-kmsgrab
getcap ~/.local/bin/ffmpeg-kmsgrab   # debe listar cap_sys_admin+ep
```

Y se corre con:

```sh
nix shell nixpkgs#whisper-cpp -c ./ressy-clips -backend kmsgrab \
  -ffmpeg-bin ~/.local/bin/ffmpeg-kmsgrab -dri-device /dev/dri/card1 \
  -whisper-model ~/.local/share/ressy-clips/models/ggml-base-q5_1.bin
```

## Notas

- Sin whisper/modelo el daemon sigue grabando y avisa por log que la voz está desactivada.
- La voz se procesa local (gate por actividad + whisper.cpp por enunciado); no sale audio a la red.
