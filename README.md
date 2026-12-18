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

3. **Subida a Drive (opcional, manual)**: el programa no se conecta directamente a Google. Si quieres los clips en Drive, configura rclone tú mismo una vez (fuera del programa):

   ```sh
   nix shell nixpkgs#rclone -c rclone config   # crea un remoto, p. ej. "drive", y completa el login en el navegador
   ```

   Después elige ese remoto y la carpeta destino en la TUI (paso 5). Cada clip se sube con rclone y el local se borra tras verificarse; sin remoto configurado, los clips quedan en `~/Videos/Ressy-Clips/`.

4. **Correr** (todo se autodetecta: salida landscape, fuentes pulse y modelo de whisper, que se descarga solo si falta):

   ```sh
   nix shell nixpkgs#wf-recorder nixpkgs#whisper-cpp nixpkgs#rclone -c ./ressy-clips
   # (rclone solo hace falta si configuraste un remoto Drive en el paso 3)
   ```

   Los segmentos se podan solos tras 5 min. `-no-feedback` apaga notificación y sonido; `-h` lista los flags avanzados.

5. **TUI de configuración** (`./ressy-clips tui`): tablero mínimo con el estado (daemon, Drive, modelo), elección de remoto/carpeta de Drive, y los ajustes esenciales (retención, duración por defecto, voz, avisos). `s` guarda y aplica reiniciando el daemon.

## Backend eficiente: kmsgrab evaluado y descartado en esta GPU

La ruta cero-copia (`kmsgrab` → `hwmap` a CUDA → NVENC, sin wf-recorder) se probó en la RTX 3060 con el driver propietario de NVIDIA, con la capability aplicada a una copia de ffmpeg: el import DRM→CUDA devuelve ENOSYS, la variante Vulkan→CUDA también (segundo `hwmap`), la cadena VAAPI con `nvidia-vaapi-driver` upstream falla en encode (ENOSYS) y la variante con copia por RAM (`hwdownload` → `hwupload_cuda`) graba a ~9 fps (el readback síncrono es el cuello). Inaceptable para 1080p60, así que el backend por defecto sigue siendo wf-recorder, que sí entrega 60 fps reales (~21 % de un núcleo y ~460 MB RSS en escritorio). Sunshine resuelve esto con interop EGL↔CUDA en C++ propio (no con filtros ffmpeg); en hardware con VAAPI (Intel/AMD) kmsgrab puede ser viable, aquí no.

Para referencia, la capability que kmsgrab exige (concedida a una copia de ffmpeg) se aplica una sola vez con tu contraseña:

```sh
cp -L "$(which ffmpeg)" ~/.local/bin/ffmpeg-kmsgrab
sudo setcap cap_sys_admin+ep ~/.local/bin/ffmpeg-kmsgrab
getcap ~/.local/bin/ffmpeg-kmsgrab   # cap_sys_admin=ep
```

## Notas

- Sin whisper/modelo el daemon sigue grabando y avisa por log que la voz está desactivada.
- La voz se procesa local (gate por actividad + whisper.cpp por enunciado); no sale audio a la red.
