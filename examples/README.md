# Exemplos

Programas curtos que mostram a biblioteca numa ligação real. Eles ficam num módulo Go separado, para que o SQLite e o QR no terminal não entrem no `go.mod` da biblioteca.

| Pasta | O que mostra |
| --- | --- |
| [audio](audio) | Atender e fazer chamadas de voz, enviando um arquivo de áudio e gravando o que chega |
| [video](video) | Chamadas de vídeo com ffmpeg, aceitando a câmera ligada no meio de uma chamada de voz |
| [internal/session](internal/session) | Login por QR, sessão em SQLite e criação do `voip.Client` |
| [internal/callio](internal/callio) | Envio e gravação de áudio PCM em tempo real e encerramento da chamada |

## Requisitos

- libopus e `pkg-config` (veja o [README principal](../README.md#requisitos))
- `ffmpeg`, para o exemplo de vídeo e para converter áudio

## Compilar

```sh
cd examples
go build -o bin/ ./...
```

Os programas ficam em `examples/bin/`.

## Login

Na primeira execução aparece um QR no terminal. Escaneie em WhatsApp > Aparelhos conectados. A sessão fica em `whatsapp.db` (mude com `-db`) e é reaproveitada depois.

Não rode dois programas com o mesmo `whatsapp.db` ao mesmo tempo.

## Áudio

O áudio entra e sai como PCM 16 bits, 16 kHz, mono. Para converter qualquer arquivo:

```sh
ffmpeg -i musica.mp3 -f s16le -ar 16000 -ac 1 entrada.pcm
```

Receber ligações (atende sozinho):

```sh
bin/audio -in entrada.pcm listen
```

Ligar para alguém:

```sh
bin/audio -in entrada.pcm call 5511999999999
```

O que o outro lado falou fica em `recebido.pcm` (mude com `-out`):

```sh
ffplay -f s16le -ar 16000 -ch_layout mono recebido.pcm
```

`Ctrl+C` desliga a chamada e sai.

## Vídeo

Envia um vídeo em loop, ou uma imagem de teste se `-video` ficar vazio, e grava o vídeo recebido em `recebido.h264` (mude com `-video-out`).

```sh
bin/video -in entrada.pcm -video clipe.mp4 listen
bin/video -in entrada.pcm -video clipe.mp4 call 5511999999999
```

No `listen`, chamadas de vídeo são atendidas com vídeo. Se a chamada começar só com áudio e o outro lado ligar a câmera, o vídeo é aceito na hora.

```sh
ffplay recebido.h264
```
