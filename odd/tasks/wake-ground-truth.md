# Afinar el wake con ground truth auditivo (Gemini sobre los dumps)

## Specs
- S1: «escucha con tu modalidad de audio los WAV de ~/.cache/ressy-clips/candidates/ y etiqueta qué se dijo en cada uno para afinar la detección»
- S2: «controla mi navegador, entra a la pagina de gemini, siempre toma capturas para que veas que esta pasando, y ahi puedes subir el archivo y escribirle el prompt para que te diga que dice el audio»
- S3: «porque cres ua nueva conversacion para cada audio?, hazlo en la misma conversacion»
- S4: «y diferencialo de lo que whisper detecto»
- S5: «automatiza todo hasta que el wake sea fino y perfecto»
- S6: «tienes ahi gemini para que te diga exactamente que dice cada audio, tienes que trabajar en eso»

## Tasks
- T1 (S1,S2,S3,S6) Etiquetar los 30 WAV con Gemini vía CDP en una sola conversación — inline — hecho (evidencia: ground-truth.jsonl, 30/30)
- T2 (S4) Diferencial Gemini vs Whisper guardado — inline — hecho (ground-truth-diff.md)
- T3 (S1,S5) Extraer características del detector por WAV y medir separabilidad contra el ground truth — inline — hecho
- T4 (S5) Ajustar el detector de wake y fijar regresión con los dumps etiquetados — inline — en curso

## Log
- L1: «Lee ~/.local/share/ressy-diag/ESTADO.md completo. Después escucha con tu modalidad de audio los WAV de ~/.cache/ressy-clips/candidates/ y etiqueta qué se dijo en cada uno para afinar la detección, siguiendo las reglas del archivo: nada pesado en nixos-pc, cómputo en nixos-laptop. puedes oir audios no? sin usar herramientas tu como modelo»
- L2: «controla mi navegador, entra a la pagina de gemini, siempre toma capturas para que veas que esta pasando, y ahi puedes subir el archivo y escribirle el prompt para que te diga que dice el audio y eso» → «tengo helium» → «tiene para controlar de manera remota ese navegador, es un puerto abierto» → «que mierda haces?, es lo tipico de controlar el navegador sin mcp ni mierdas raras, porque mierda lanzas mcp» → «porque cres ua nueva conversacion para cada audio?, hazlo en la misma conversacion» → «y diferencialo de lo que whisper detecto» → «listo, con eso podemos afinar mejor todo, sin problemas, automatiza todo hasta que el wake sea fino y perfecto» → «pero tienes ahi gemini para que te diga exactamente que dice cada audio, tienes que trabajar en eso»
- L3: Helium estaba abierto sin `--remote-debugging-port` (instancia con `--app-id`); se relanzó con `--remote-debugging-port=9222 --remote-debugging-address=127.0.0.1 --restore-last-session` y se controló por CDP directo (Node + WebSocket, sin MCP). El input de medios de Gemini no lista audio: se le añadió `accept="audio/*,video/*,image/*"` y el WAV se adjuntó igual.
- L4: Ground truth de 30 dumps (1 sola conversación, un WAV por turno): 1 positivo real (10:52:10 «Resy, clipea esto.») y 29 negativos (charla, letra de YouTube «I found a place that I can call home», risa, carraspeo, silencio). Evidencia: `~/.local/share/ressy-diag/ground-truth.jsonl` y el diferencial `ground-truth-diff.md`.
- L5: El detector acústico no separa: positivo dist=23.6 plateau=25.2 w28=5; 29 negativos dist 19.0–27.2 plateau 21.9–29.6 w28 1–10; 23 negativos tienen menos distancia que el único positivo. Cualquier umbral que acepte el positivo acepta ~21/29 negativos. openWakeWord entrenado tampoco: base 0.566 vs max negativo 0.967; combinado 0.024 vs 0.026 (margen −0.002).
- L6: La causa del FP es el prompt sesgado de whisper: alucina «Ressy, clipea un minuto.» en 2 negativos (095455.961 y 100101.347) que pasan la vía rápida. La pasada sin sesgo sí separa: conserva verbo de clip en el positivo real («Recyclipea esto.») y en 5/5 órdenes reales grabadas, y no lo produce en los 2 FP. Regla medida: actual 1/1 TP con 2/29 FP → + verbo de clip en pasada sin sesgo 1/1 TP con 0/29 FP.
- L7: «y diferencialo de lo que whisper detecto» + «pero tienes ahi gemini para que te diga exactamente que dice cada audio»: el diff contra las 8 transcripciones previas de whisper quedó en `ground-truth-diff.md`; whisper (prompt) erró en 6 de 8 y coincidió en los 2 reales.
- L8: Decisión (autónoma, reversible): el gate de texto sin sesgo se aplica en `fastAccept`, usado por `confirmOrder` y por el `Run` del daemon; en vía rápida se transcriben neutral/noPrompt una sola vez de forma síncrona. La ruta de auditoría queda intacta. Alternativa rechazada: subir el umbral acústico (empeora TP sin bajar FP). Riesgo asumido: la vía rápida ahora paga una transcripción síncrona extra antes de aceptar.
