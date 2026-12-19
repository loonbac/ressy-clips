#!/usr/bin/env python3
"""Prototype: openWakeWord wake-phrase gate + custom verifier (medición aislada).

Objetivo: medir si openWakeWord (base + verificador custom) separa mejor que el
detector MFCC-DTW actual para los comandos reales del dueño en español.
NO es código de producción; no commitear.

Uso (en nixos-laptop, NO en nixos-pc; requiere LD_LIBRARY_PATH para libstdc++ en NixOS):
  ssh loonbac@100.81.168.104
  cd /tmp/oww-proto && python3 -m venv .venv
  .venv/bin/pip install openwakeword onnxruntime numpy soundfile
  # copiar wavs desde nixos-pc:
  # scp /tmp/ressy-user-voice.wav /tmp/ressy-hum2.wav /tmp/throat-synth.wav loonbac@100.81.168.104:/tmp/oww-proto/
  export LD_LIBRARY_PATH=/nix/store/<gcc-lib>/lib:$LD_LIBRARY_PATH
  .venv/bin/python tools/openwakeword-prototype.py \
    --user-wav /tmp/oww-proto/ressy-user-voice.wav \
    --hum-wav /tmp/oww-proto/ressy-hum2.wav \
    --throat-wav /tmp/oww-proto/throat-synth.wav \
    --work-dir /tmp/oww-proto \
    --model /tmp/oww-proto/ressy_clipea.onnx \
    --verifier /tmp/oww-proto/ressy_clipea_verifier.pkl

Modos:
  --train-base    Intenta entrenar modelo base "ressy clipea" (requiere piper-sample-generator
                  + voz Piper en español + datos de aumento; ver bloqueadores en docstring/reporte).
  --train-verifier Entrena verificador custom con positivos/negativos del dueño.
  --eval          Evalúa base-only y base+verifier sobre los casos retenidos.
  --latency       Mide latencia streaming (chunk 80 ms) sobre wav mixto de 60 s.

Rerun (medición completa, si ya existen modelo+verificador):
  ssh loonbac@100.81.168.104 "bash -lc 'export LD_LIBRARY_PATH=/nix/store/3r57nrabqka34f0rscv7i167sivz3fly-gcc-16.2.0-lib/lib:$LD_LIBRARY_PATH; \
    cd /tmp/oww-proto && .venv/bin/python /tmp/openwakeword-prototype.py \
      --user-wav /tmp/oww-proto/ressy-user-voice.wav --hum-wav /tmp/oww-proto/ressy-hum2.wav \
      --throat-wav /tmp/oww-proto/throat-synth.wav --work-dir /tmp/oww-proto \
      --model /tmp/oww-proto/ressy_clipea.onnx --verifier /tmp/oww-proto/ressy_clipea_verifier.pkl \
      --eval --latency'"
"""
from __future__ import annotations

import argparse
import json
import os
import time
from dataclasses import dataclass
from typing import Dict, List, Optional, Tuple

import numpy as np
import soundfile as sf

# Segmentos (s, 16 kHz) dentro de ressy-user-voice.wav (según tarea).
PHRASE_BOUNDS = {
    "esto": (28.6, 29.9),
    "esto2": (31.6, 32.6),
    "saca": (35.6, 36.2),
    "cuarenta": (38.0, 39.6),
    "minuto": (41.7, 43.0),
    "eso": (45.0, 46.0),
}
# Positivos verificador: primeros ~0.7 s de esto/esto2/eso (wake portion).
VERIFIER_POSITIVE = {
    "esto_wake": (28.6, 29.3),
    "esto2_wake": (31.6, 32.3),
    "eso_wake": (45.0, 45.7),
}
# Held-out positivos (evaluación): inicios de cuarenta/minuto.
HELD_OUT_POSITIVE = {
    "cuarenta_start": (38.0, 38.7),
    "minuto_start": (41.7, 42.4),
}
# Negativos verificador: colas sin prefijo (cortar primeros 0.6 s) + gap ambiente.
VERIFIER_NEGATIVE_TAILS = {
    "esto_tail": (29.2, 29.9),       # tras wake
    "esto2_tail": (32.2, 32.6),
    "saca_tail": (35.6, 36.2),        # sin wake, comando puro (corto)
    "cuarenta_tail": (38.6, 39.6),    # corta prefijo 0.6s de cuarenta (38.0+0.6)
    "minuto_tail": (42.3, 43.0),      # corta prefijo 0.6s de minuto (41.7+0.6)
    "eso_tail": (45.6, 46.0),
}
AMBIENT_GAPS = {"ambient_33_34": (33.0, 34.0)}


@dataclass
class CaseResult:
    name: str
    kind: str
    base_max: float
    verifier_max: Optional[float]
    combined_max: Optional[float]
    frames: int


def read_wav(path: str) -> Tuple[np.ndarray, int]:
    audio, sr = sf.read(path, dtype="float32")
    if audio.ndim > 1:
        audio = np.mean(audio, axis=1)
    return np.asarray(audio, dtype=np.float32), int(sr)


def slice_audio(audio: np.ndarray, sr: int, start_s: float, end_s: float) -> np.ndarray:
    s = max(0, int(start_s * sr))
    e = min(len(audio), int(end_s * sr))
    seg = audio[s:e]
    if len(seg) == 0:
        raise ValueError(f"segmento vacío {start_s}-{end_s}s (dur={len(audio)/sr:.2f}s)")
    return seg


def ensure_16k(audio: np.ndarray, sr: int) -> np.ndarray:
    if sr == 16000:
        return audio.astype(np.float32)
    # resample lineal simple (suficiente para prototipo; no scipy dependency dura)
    x_old = np.linspace(0, 1, num=len(audio), endpoint=False)
    n_new = int(len(audio) * 16000 / sr)
    x_new = np.linspace(0, 1, num=n_new, endpoint=False)
    return np.interp(x_new, x_old, audio).astype(np.float32)


def frame_audio(audio: np.ndarray, frame_ms: int = 80, sr: int = 16000) -> List[np.ndarray]:
    n = int(sr * frame_ms / 1000)
    return [audio[i:i+n] for i in range(0, max(0, len(audio) - n + 1), n)]


def pick_energy_windows(audio: np.ndarray, sr: int, win_s: float = 2.0, count: int = 3) -> List[Tuple[str, np.ndarray]]:
    win = int(win_s * sr)
    if len(audio) < win:
        return [(f"0.00-{len(audio)/sr:.2f}", audio)]
    scored: List[Tuple[float, int]] = []
    for start in range(0, len(audio) - win + 1, win // 2):
        seg = audio[start:start+win]
        scored.append((float(np.sqrt(np.mean(seg * seg))), start))
    scored.sort(key=lambda x: x[0], reverse=True)
    # pick top non-overlapping
    picked: List[Tuple[str, np.ndarray]] = []
    used: List[int] = []
    for rms, start in scored:
        if any(abs(start - u) < win for u in used):
            continue
        used.append(start)
        end = start + win
        picked.append((f"{start/sr:.2f}-{end/sr:.2f}", audio[start:end]))
        if len(picked) >= count:
            break
    return picked


def load_model(model_path: str, verifier_path: Optional[str] = None):
    from openwakeword.model import Model
    # openwakeword 0.4.0 API
    model = Model(wakeword_model_paths=[model_path])
    return model


def score_audio(model, audio: np.ndarray, sr: int = 16000, frame_ms: int = 80,
                verifier=None, model_key: Optional[str] = None) -> Tuple[float, Optional[float], int]:
    """Devuelve (max_base, max_verifier_or_None, n_frames)."""
    audio = ensure_16k(audio, sr)
    frames = frame_audio(audio, frame_ms=frame_ms, sr=16000)
    if not frames:
        return 0.0, None, 0
    base_max = 0.0
    ver_max: Optional[float] = None
    # reset internal state if available
    if hasattr(model, "reset"):
        try:
            model.reset()
        except Exception:
            pass
    if hasattr(model, "prediction_buffer"):
        try:
            for k in list(model.prediction_buffer.keys()):
                model.prediction_buffer[k].clear()
        except Exception:
            pass
    verifier_source = None
    if verifier is not None:
        if hasattr(model, "get_features"):
            verifier_source = "get_features"
        elif hasattr(model, "feature_buffer"):
            verifier_source = "feature_buffer"
        else:
            raise RuntimeError("verifier requested but model exposes no verifier feature source")
    key = model_key
    for fr in frames:
        # openWakeWord expects int16 16k frame of 80ms (1280 samples) typically
        pcm = (np.clip(fr, -1.0, 1.0) * 32767).astype(np.int16)
        pred = model.predict(pcm)
        if key is None:
            # take first key
            key = next(iter(pred.keys()))
        score = float(pred.get(key, 0.0))
        if score > base_max:
            base_max = score
        if verifier is not None:
            # No se tragan excepciones: un verificador roto debe fallar la medición.
            if verifier_source == "get_features":
                feats = model.get_features()
                v = float(verifier.predict_proba(feats.reshape(1, -1))[0][1])
            else:
                if key not in model.feature_buffer:
                    raise RuntimeError(f"verifier feature buffer missing key {key!r}")
                feats = np.array(model.feature_buffer[key][-1]).reshape(1, -1)
                v = float(verifier.predict_proba(feats)[0][1])
            ver_max = v if ver_max is None else max(ver_max, v)
    if verifier is not None and ver_max is None:
        raise RuntimeError("verifier produced no scores")
    return base_max, ver_max, len(frames)


def run_eval(args) -> List[CaseResult]:
    if args.verifier:
        # Los .pkl de verificador custom son artefactos pickle: cargarlos ejecuta
        # código del archivo. Este prototipo no deserializa artefactos externos;
        # si se entrena un verificador, evalúalo en la misma corrida que lo crea.
        raise SystemExit("--verifier: pickle artifacts are not loaded by this prototype (unsafe deserialization); omit --verifier or train/evaluate in one process")
    model = load_model(args.model, args.verifier)
    verifier = None
    user, sr_u = read_wav(args.user_wav)
    hum, sr_h = read_wav(args.hum_wav)
    throat, sr_t = read_wav(args.throat_wav)

    cases: List[Tuple[str, str, np.ndarray, int]] = []
    # held-out positives
    for name, (a, b) in HELD_OUT_POSITIVE.items():
        cases.append((name, "positive_heldout", slice_audio(user, sr_u, a, b), sr_u))
    # verifier positives (reference, not held-out)
    for name, (a, b) in VERIFIER_POSITIVE.items():
        cases.append((name, "positive_wake_ref", slice_audio(user, sr_u, a, b), sr_u))
    # negatives: hum slices
    for name, seg in pick_energy_windows(hum, sr_h, win_s=2.0, count=3):
        cases.append((f"hum_{name}", "negative_hum", seg, sr_h))
    # negatives: throat
    cases.append(("throat_full", "negative_throat", throat, sr_t))
    # negatives: cut-prefix tails (owner without wake)
    for name, (a, b) in VERIFIER_NEGATIVE_TAILS.items():
        cases.append((name, "negative_owner_tail", slice_audio(user, sr_u, a, b), sr_u))
    # negative ambient gap
    for name, (a, b) in AMBIENT_GAPS.items():
        cases.append((name, "negative_ambient", slice_audio(user, sr_u, a, b), sr_u))

    results: List[CaseResult] = []
    for name, kind, audio, sr in cases:
        base_max, ver_max, nframes = score_audio(model, audio, sr, frame_ms=args.frame_ms, verifier=verifier)
        combined = None
        if ver_max is not None:
            # combined: require both signals; simple product as conservative combo
            combined = base_max * ver_max
        results.append(CaseResult(name, kind, base_max, ver_max, combined, nframes))
        print(f"{kind:24s} {name:24s} base_max={base_max:.4f} ver_max={ver_max} combined={combined} frames={nframes}")
    return results


def run_latency(args) -> None:
    model = load_model(args.model, args.verifier)
    user, sr_u = read_wav(args.user_wav)
    hum, sr_h = read_wav(args.hum_wav)
    throat, sr_t = read_wav(args.throat_wav)
    # build ~60s mixed wav: hum + user slice + throat + hum...
    parts = [hum[:sr_h*20], user, hum[:sr_h*20], throat, hum[:sr_h*15]]
    mix = np.concatenate([ensure_16k(p, sr) for p, sr in [(parts[0], sr_h), (parts[1], sr_u), (parts[2], sr_h), (parts[3], sr_t), (parts[4], sr_h)]])
    # trim/pad to ~60s
    target = 60 * 16000
    if len(mix) > target:
        mix = mix[:target]
    else:
        reps = int(np.ceil(target / max(1, len(mix))))
        mix = np.tile(mix, reps)[:target]
    frames = frame_audio(mix, frame_ms=args.frame_ms, sr=16000)
    # reset
    if hasattr(model, "reset"):
        try: model.reset()
        except Exception: pass
    t0 = time.perf_counter()
    for fr in frames:
        pcm = (np.clip(fr, -1.0, 1.0) * 32767).astype(np.int16)
        model.predict(pcm)
    dt = time.perf_counter() - t0
    audio_s = len(mix) / 16000
    print(f"latency: audio={audio_s:.2f}s compute={dt:.3f}s ratio={audio_s/dt:.2f}x realtime frames={len(frames)} frame_ms={args.frame_ms}")
    if args.model and os.path.exists(args.model):
        print(f"model_size_bytes={os.path.getsize(args.model)}")
    if args.verifier and os.path.exists(args.verifier):
        print(f"verifier_size_bytes={os.path.getsize(args.verifier)}")


def train_verifier(args) -> None:
    """Entrena verificador custom (openwakeword 0.4.0)."""
    from openwakeword.custom_verifier_model import train_custom_verifier
    out = os.path.join(args.work_dir, "verifier_data")
    pos_dir = os.path.join(out, "positive")
    neg_dir = os.path.join(out, "negative")
    os.makedirs(pos_dir, exist_ok=True)
    os.makedirs(neg_dir, exist_ok=True)
    user, sr_u = read_wav(args.user_wav)
    hum, sr_h = read_wav(args.hum_wav)
    throat, sr_t = read_wav(args.throat_wav)

    def write(path, audio, sr):
        sf.write(path, ensure_16k(audio, sr), 16000)

    for name, (a, b) in VERIFIER_POSITIVE.items():
        write(os.path.join(pos_dir, f"{name}.wav"), slice_audio(user, sr_u, a, b), sr_u)
    for name, (a, b) in VERIFIER_NEGATIVE_TAILS.items():
        write(os.path.join(neg_dir, f"{name}.wav"), slice_audio(user, sr_u, a, b), sr_u)
    for name, (a, b) in AMBIENT_GAPS.items():
        write(os.path.join(neg_dir, f"{name}.wav"), slice_audio(user, sr_u, a, b), sr_u)
    for name, seg in pick_energy_windows(hum, sr_h, win_s=2.0, count=4):
        safe = name.replace('.', '_').replace('-', '_')
        write(os.path.join(neg_dir, f"hum_{safe}.wav"), seg, sr_h)
    write(os.path.join(neg_dir, "throat.wav"), throat, sr_t)

    print(f"verifier data: pos={len(os.listdir(pos_dir))} neg={len(os.listdir(neg_dir))} dir={out}")
    ver_path = args.verifier or os.path.join(args.work_dir, "ressy_clipea_verifier.pkl")
    # openwakeword 0.4.0: (positive_reference_clips, negative_reference_clips, output_path, model_name)
    train_custom_verifier(
        positive_reference_clips=pos_dir,
        negative_reference_clips=neg_dir,
        output_path=ver_path,
        model_name=args.model,
    )
    print(f"verifier saved: {ver_path}")


def main():
    ap = argparse.ArgumentParser(description="openWakeWord prototype measurement (research only)")
    ap.add_argument("--user-wav", required=True)
    ap.add_argument("--hum-wav", required=True)
    ap.add_argument("--throat-wav", required=True)
    ap.add_argument("--work-dir", required=True)
    ap.add_argument("--model", help="Path to base .onnx model (wakeword_models)")
    ap.add_argument("--verifier", help="Path to custom verifier .pkl")
    ap.add_argument("--train-base", action="store_true", help="(bloqueado si no hay Piper+voz es+datos) intenta entrenar base")
    ap.add_argument("--train-verifier", action="store_true")
    ap.add_argument("--eval", action="store_true")
    ap.add_argument("--latency", action="store_true")
    ap.add_argument("--frame-ms", type=int, default=80)
    args = ap.parse_args()
    if args.frame_ms != 80:
        raise SystemExit("--frame-ms must be 80: openWakeWord streaming API expects 80 ms frames (1280 samples)")

    os.makedirs(args.work_dir, exist_ok=True)
    print("work_dir=", args.work_dir)
    print("model=", args.model)
    print("verifier=", args.verifier)

    if args.train_base:
        print("BLOQUEADOR: entrenamiento base requiere piper-sample-generator + voz Piper en español + datos de aumento (RIR/ruido/FMA).")
        print("Ver reporte: piper-phonemize no instalable via pip en este entorno; no hay voz es_* en piper-sample-generator/models;")
        print("descarga de voz en_US sola ~204MB y datasets de aumento >>500MB. No se finge entrenamiento.")
        raise SystemExit(2)

    if args.train_verifier:
        if not args.model:
            raise SystemExit("--model requerido para --train-verifier")
        train_verifier(args)

    if args.eval:
        if not args.model:
            raise SystemExit("--model requerido para --eval")
        run_eval(args)

    if args.latency:
        if not args.model:
            raise SystemExit("--model requerido para --latency")
        run_latency(args)

    if not any([args.train_base, args.train_verifier, args.eval, args.latency]):
        print("Nada que hacer. Use --eval/--latency/--train-verifier/--train-base.")


if __name__ == "__main__":
    main()
