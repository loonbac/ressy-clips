#!/usr/bin/env python3
"""Prototype: speaker-embedding gate (ECAPA/CAMP++ family via sherpa-onnx).

Medición aislada (NO producción). Compara embeddings del hablante dueño contra
frases del propio dueño, negativos (tarareo, carraspeo, silencio) y proxies de
"otro hablante" (pitch-shift +/-20% con ffmpeg asetrate+atempo).

Uso (en el laptop, con el venv y el LD_LIBRARY_PATH de libstdc++ si hace falta):
  LD_LIBRARY_PATH=/nix/store/<gcc-lib>/lib \
    /tmp/ecapa-proto/.venv/bin/python tools/ecapa-prototype.py \
      --model /tmp/ecapa-proto/3dspeaker_speech_campplus_sv_en_voxceleb_16k.onnx \
      --user-wav /tmp/ecapa-proto/ressy-user-voice.wav \
      --hum-wav /tmp/ecapa-proto/ressy-hum2.wav \
      --throat-wav /tmp/ecapa-proto/throat-synth.wav \
      --work-dir /tmp/ecapa-proto

Requisitos: sherpa-onnx, numpy, soundfile; ffmpeg en PATH para los proxies.
No modifica código de producción; no commitear.
"""
from __future__ import annotations

import argparse
import os
import subprocess
import sys
import time
from dataclasses import dataclass
from typing import List, Tuple

import numpy as np
import soundfile as sf


# Segmentos (segundos, 16 kHz) dentro de ressy-user-voice.wav.
ENROLL = {
    "esto": (28.6, 29.9),
    "esto2": (31.6, 32.6),
    "eso": (45.0, 46.0),
}
OWNER_HELD_OUT = {
    "saca": (35.6, 36.2),
    "cuarenta": (38.0, 39.6),
    "minuto": (41.7, 43.0),
}
SILENCE_GAPS = {
    "silence_33.0_34.0": (33.0, 34.0),
}


@dataclass
class Emb:
    name: str
    emb: np.ndarray
    kind: str  # owner_enroll | owner_heldout | negative_hum | negative_throat | silence | proxy_pitch


def read_wav(path: str) -> Tuple[np.ndarray, int]:
    audio, sr = sf.read(path, dtype="float32")
    if audio.ndim > 1:
        audio = audio.mean(axis=1)
    return np.asarray(audio, dtype=np.float32), int(sr)


def slice_audio(audio: np.ndarray, sr: int, start_s: float, end_s: float) -> np.ndarray:
    s = max(0, int(start_s * sr))
    e = min(len(audio), int(end_s * sr))
    seg = audio[s:e]
    if len(seg) == 0:
        raise ValueError(f"segmento vacío {start_s}-{end_s}s (dur={len(audio)/sr:.2f}s)")
    return seg


def cosine(a: np.ndarray, b: np.ndarray) -> float:
    na = float(np.linalg.norm(a))
    nb = float(np.linalg.norm(b))
    if na == 0.0 or nb == 0.0:
        return 0.0
    return float(np.dot(a, b) / (na * nb))


def make_extractor(model_path: str, num_threads: int = 1):
    import sherpa_onnx

    cfg = sherpa_onnx.SpeakerEmbeddingExtractorConfig(
        model=model_path,
        num_threads=num_threads,
        debug=False,
        provider="cpu",
    )
    return sherpa_onnx.SpeakerEmbeddingExtractor(cfg)


def embed(extractor, audio: np.ndarray, sr: int) -> np.ndarray:
    stream = extractor.create_stream()
    stream.accept_waveform(sr, audio)
    stream.input_finished()
    if not extractor.is_ready(stream):
        # pad short audio with zeros to satisfy model window
        pad = np.zeros(max(0, sr // 2 - len(audio)), dtype=np.float32)
        stream = extractor.create_stream()
        stream.accept_waveform(sr, np.concatenate([audio, pad]))
        stream.input_finished()
    if not extractor.is_ready(stream):
        # last resort: repeat
        rep = np.tile(audio, max(1, int(np.ceil((sr * 0.6) / max(1, len(audio))))))
        stream = extractor.create_stream()
        stream.accept_waveform(sr, rep.astype(np.float32))
        stream.input_finished()
    if not extractor.is_ready(stream):
        raise RuntimeError(f"extractor no listo para segmento de {len(audio)/sr:.3f}s")
    return np.asarray(extractor.compute(stream), dtype=np.float32)


def pick_energy_windows(audio: np.ndarray, sr: int, win_s: float = 1.5, count: int = 3) -> List[Tuple[str, np.ndarray]]:
    win = int(win_s * sr)
    if len(audio) < win:
        return [(f"0.00-{len(audio)/sr:.2f}", audio)]
    best: List[Tuple[float, int]] = []
    for start in range(0, len(audio) - win + 1, win // 2):
        seg = audio[start : start + win]
        rms = float(np.sqrt(np.mean(seg * seg)))
        best.append((rms, start))
    best.sort(reverse=True)
    # pick top non-overlapping-ish by taking in order and skipping close ones
    picked: List[Tuple[str, np.ndarray]] = []
    used: List[int] = []
    for rms, start in best:
        if any(abs(start - u) < win for u in used):
            continue
        used.append(start)
        end = start + win
        picked.append((f"{start/sr:.2f}-{end/sr:.2f}", audio[start:end]))
        if len(picked) >= count:
            break
    return picked


def pitch_shift(ffmpeg: str, src: np.ndarray, sr: int, factor: float, out_path: str) -> np.ndarray:
    """Pitch shift via asetrate+atempo (preserva duración aproximada)."""
    tmp_in = out_path + ".in.wav"
    sf.write(tmp_in, src, sr)
    asetrate = int(sr * factor)
    atempo = 1.0 / factor
    # atempo must be in [0.5,2.0]; our factors 0.8/1.2 are fine
    cmd = [
        ffmpeg, "-y", "-v", "error",
        "-i", tmp_in,
        "-af", f"asetrate={asetrate},aresample={sr},atempo={atempo:.6f}",
        out_path,
    ]
    subprocess.run(cmd, check=True)
    audio, out_sr = read_wav(out_path)
    # ensure same length ballpark not required; just return
    if out_sr != sr:
        raise RuntimeError(f"sr inesperado {out_sr}")
    try:
        os.remove(tmp_in)
    except OSError:
        pass
    return audio


def measure_latency(extractor, audio: np.ndarray, sr: int, repeats: int = 15) -> List[float]:
    times: List[float] = []
    for _ in range(repeats):
        t0 = time.perf_counter()
        _ = embed(extractor, audio, sr)
        times.append((time.perf_counter() - t0) * 1000.0)
    return times


def main() -> int:
    ap = argparse.ArgumentParser(description="Prototipo ECAPA/CAMP++ speaker gate (medición).")
    ap.add_argument("--model", required=True, help="Ruta al .onnx de speaker embedding (sherpa-onnx).")
    ap.add_argument("--user-wav", required=True, help="WAV del dueño (16 kHz) con frases de comando.")
    ap.add_argument("--hum-wav", required=True, help="WAV de tarareo del dueño (negativo).")
    ap.add_argument("--throat-wav", required=True, help="WAV de carraspeo sintético (negativo).")
    ap.add_argument("--work-dir", default="/tmp/ecapa-proto", help="Dir para temporales (pitch-shift).")
    ap.add_argument("--ffmpeg", default="ffmpeg", help="Binario ffmpeg.")
    ap.add_argument("--threads", type=int, default=1)
    ap.add_argument("--repeats", type=int, default=15, help="Repeticiones para latencia.")
    args = ap.parse_args()

    os.makedirs(args.work_dir, exist_ok=True)

    print(f"model: {args.model}")
    try:
        size = os.path.getsize(args.model)
        print(f"model_size: {size} bytes ({size/1024/1024:.2f} MiB)")
    except OSError as e:
        print(f"model_size: error {e}")

    user, sr = read_wav(args.user_wav)
    hum, sr_h = read_wav(args.hum_wav)
    throat, sr_t = read_wav(args.throat_wav)
    if sr_h != sr or sr_t != sr:
        print(f"WARNING: sample rates difieren user={sr} hum={sr_h} throat={sr_t}", file=sys.stderr)

    extractor = make_extractor(args.model, num_threads=args.threads)
    print(f"embedding_dim: {extractor.dim}")
    print(f"sample_rate: {sr}")

    # Enrollment
    enroll_embs: List[Emb] = []
    for name, (a, b) in ENROLL.items():
        emb = embed(extractor, slice_audio(user, sr, a, b), sr)
        enroll_embs.append(Emb(name=name, emb=emb, kind="owner_enroll"))
        print(f"enroll {name} {a}-{b}s norm={np.linalg.norm(emb):.4f}")

    enroll_mean = np.mean(np.stack([e.emb for e in enroll_embs], axis=0), axis=0)
    enroll_mean = enroll_mean / max(1e-9, float(np.linalg.norm(enroll_mean)))
    # also keep normalized per-enroll for max-sim
    enroll_normed = [(e.name, e.emb / max(1e-9, float(np.linalg.norm(e.emb)))) for e in enroll_embs]

    def score(seg_name: str, seg_audio: np.ndarray, kind: str) -> dict:
        emb = embed(extractor, seg_audio, sr)
        emb_n = emb / max(1e-9, float(np.linalg.norm(emb)))
        mean_sim = cosine(emb_n, enroll_mean)
        per = {n: cosine(emb_n, e) for n, e in enroll_normed}
        max_name = max(per, key=per.get)
        return {
            "name": seg_name,
            "kind": kind,
            "mean_sim": mean_sim,
            "max_sim": per[max_name],
            "max_sim_enroll": max_name,
            "dur_s": len(seg_audio) / sr,
        }

    rows: List[dict] = []

    # Owner held-out
    for name, (a, b) in OWNER_HELD_OUT.items():
        rows.append(score(name, slice_audio(user, sr, a, b), "owner_heldout"))

    # Silence / ambient gap
    for name, (a, b) in SILENCE_GAPS.items():
        rows.append(score(name, slice_audio(user, sr, a, b), "silence"))

    # Hum negatives (3 energy-picked windows)
    for label, seg in pick_energy_windows(hum, sr_h, win_s=1.5, count=3):
        rows.append(score(f"hum_{label}", seg, "negative_hum"))

    # Throat negatives (up to 3 windows; file is short)
    for label, seg in pick_energy_windows(throat, sr_t, win_s=1.0, count=3):
        rows.append(score(f"throat_{label}", seg, "negative_throat"))

    # Pitch-shift proxies (weak other-speaker proxy) for held-out phrases
    for name, (a, b) in OWNER_HELD_OUT.items():
        seg = slice_audio(user, sr, a, b)
        for factor, tag in [(1.2, "+20pct"), (0.8, "-20pct")]:
            out = os.path.join(args.work_dir, f"pitch_{name}_{tag.replace('+','plus').replace('-','minus').replace('%','')}.wav")
            try:
                shifted = pitch_shift(args.ffmpeg, seg, sr, factor, out)
                rows.append(score(f"{name}_pitch{tag}", shifted, "proxy_pitch"))
            except Exception as e:
                rows.append({
                    "name": f"{name}_pitch{tag}",
                    "kind": "proxy_pitch",
                    "mean_sim": float("nan"),
                    "max_sim": float("nan"),
                    "max_sim_enroll": "err",
                    "dur_s": float("nan"),
                    "error": str(e),
                })

    # Report table
    print()
    print("=== RESULTADOS ===")
    header = f"{'case':<28} {'kind':<16} {'dur_s':>6} {'mean_sim':>9} {'max_sim':>9} {'max_enroll':>10}"
    print(header)
    print("-" * len(header))
    for r in rows:
        err = r.get("error")
        if err:
            print(f"{r['name']:<28} {r['kind']:<16} {'ERR':>6} {'nan':>9} {'nan':>9} {'-':>10}  # {err}")
        else:
            print(f"{r['name']:<28} {r['kind']:<16} {r['dur_s']:>6.2f} {r['mean_sim']:>9.4f} {r['max_sim']:>9.4f} {r['max_sim_enroll']:>10}")

    # Summary by kind
    print()
    print("=== RESUMEN POR TIPO ===")
    kinds = ["owner_heldout", "proxy_pitch", "negative_hum", "negative_throat", "silence"]
    for k in kinds:
        vals = [r["mean_sim"] for r in rows if r["kind"] == k and not r.get("error")]
        if vals:
            print(f"{k:<16} n={len(vals):<2} mean={np.mean(vals):.4f} min={np.min(vals):.4f} max={np.max(vals):.4f}")

    # Latency
    print()
    print("=== LATENCIA (CPU) ===")
    test_seg = slice_audio(user, sr, 38.0, 39.6)  # "cuarenta" ~1.6s
    # warmup
    for _ in range(3):
        embed(extractor, test_seg, sr)
    times = measure_latency(extractor, test_seg, sr, repeats=args.repeats)
    print(f"segmento: cuarenta 38.0-39.6s ({len(test_seg)/sr:.2f}s), repeats={args.repeats}, threads={args.threads}")
    print(f"latency_ms: median={np.median(times):.2f} mean={np.mean(times):.2f} min={np.min(times):.2f} max={np.max(times):.2f}")

    # Simple threshold suggestion (descriptive)
    owner_vals = [r["mean_sim"] for r in rows if r["kind"] == "owner_heldout" and not r.get("error")]
    neg_vals = [r["mean_sim"] for r in rows if r["kind"] in ("negative_hum", "negative_throat", "silence") and not r.get("error")]
    if owner_vals and neg_vals:
        gap = min(owner_vals) - max(neg_vals)
        print()
        print("=== MARGEN (descriptivo) ===")
        print(f"owner_heldout min={min(owner_vals):.4f}  negatives_max={max(neg_vals):.4f}  gap={gap:.4f}")
        if gap > 0:
            mid = (min(owner_vals) + max(neg_vals)) / 2
            print(f"umbral sugerido (punto medio, solo descriptivo): {mid:.4f}")
        else:
            print("sin margen limpio: hay solapamiento entre owner y negativos")

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
