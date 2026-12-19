#!/usr/bin/env python3
"""Genera las plantillas MFCC del wake-word «Ressy» para el gate DTW de Go.

La fuente es una grabación real del usuario (seis frases medidas en el
micrófono de esta máquina); el audio NO se versiona, solo las plantillas
numéricas derivadas. Los parámetros de MFCC deben coincidir exactamente con
internal/voice/wake.go: pre-énfasis 0.97, frames de 25 ms / salto 10 ms,
ventana Hann simétrica, FFT 512, 26 bancos mel, 12 MFCC (c1..c12) y
normalización por media del segmento. Local distance normalizada por DTW.

Uso:  uv run --with numpy python3 tools/generate_wake_templates.py <grabacion.wav> <salida.json>
"""
import json
import math
import struct
import sys
import wave

import numpy as np

SR = 16000
# Inicios (s) de las seis frases «Ressy, …» en la grabación fuente.
PHRASE_STARTS = [28.6, 31.6, 35.6, 38.0, 41.7, 45.0]
WINDOW_S = 0.5


def mfcc(x: np.ndarray, sr: int = SR) -> np.ndarray:
    win, hop = 400, 160
    if len(x) < win:
        x = np.pad(x, (0, win - len(x)))
    pre = np.concatenate([[x[0]], x[1:] - 0.97 * x[:-1]])
    frames = []
    for i in range(0, max(1, len(pre) - win + 1), hop):
        fr = pre[i:i + win]
        if len(fr) < win:
            fr = np.pad(fr, (0, win - len(fr)))
        frames.append(fr * np.hanning(win))
    spec = np.abs(np.fft.rfft(np.array(frames), n=512)) ** 2

    def hz2mel(f):
        return 2595 * math.log10(1 + f / 700)

    def mel2hz(m):
        return 700 * (10 ** (m / 2595) - 1)

    lo, hi = hz2mel(0), hz2mel(sr / 2)
    pts = [mel2hz(lo + (hi - lo) * k / 27) for k in range(28)]
    bins = [int(round(f * 512 / sr)) for f in pts]
    fb = np.zeros((26, 257))
    for m in range(26):
        a, b, c = bins[m], bins[m + 1], bins[m + 2]
        for k in range(a, b):
            fb[m, k] = (k - a) / max(b - a, 1)
        for k in range(b, c):
            fb[m, k] = (c - k) / max(c - b, 1)
    logmel = np.log(np.maximum(spec @ fb.T, 1e-10))
    n = 26
    out = []
    for k in range(1, 13):
        out.append(np.cos(np.pi * k * (np.arange(n) + 0.5) / n))
    mf = logmel @ np.array(out).T
    return mf - mf.mean(axis=0)


def main() -> None:
    src, dst = sys.argv[1], sys.argv[2]
    w = wave.open(src)
    raw = w.readframes(w.getnframes())
    sr = w.getframerate()
    x = np.frombuffer(raw, dtype=np.int16).astype(np.float64) / 32768.0
    templates = []
    for a in PHRASE_STARTS:
        seg = x[int(a * sr):int((a + WINDOW_S) * sr)]
        feat = mfcc(seg, sr)
        templates.append([[round(float(v), 4) for v in row] for row in feat])
    with open(dst, "w") as f:
        json.dump({"window_s": WINDOW_S, "threshold": 22.0, "templates": templates}, f)
    print(f"{len(templates)} plantillas -> {dst}")


if __name__ == "__main__":
    main()
