# Exemplos

Dois programas pequenos mostrando como usar a lib numa ligação de verdade. O login é por QR code e fica salvo em `whatsapp.db`.

```sh
cd examples
go build -o audio ./audio
go build -o video ./video
```

Precisa da libopus (`brew install opus` ou `apk add opus-dev`). O exemplo de vídeo também precisa do `ffmpeg`.

## Áudio

O áudio entra e sai como PCM 16 bits, 16 kHz, mono. Para converter qualquer arquivo:

```sh
ffmpeg -i musica.mp3 -f s16le -ar 16000 -ac 1 entrada.pcm
```

Receber ligações (atende sozinho):

```sh
./audio -in entrada.pcm -out recebido.pcm listen
```

Ligar para alguém:

```sh
./audio -in entrada.pcm -out recebido.pcm call 5511999999999
```

Ouvir o que foi gravado:

```sh
ffplay -f s16le -ar 16000 -ch_layout mono recebido.pcm
```

`Ctrl+C` desliga a chamada e sai.

## Vídeo

Envia um vídeo (ou uma imagem de teste, se `-video` ficar vazio) e grava o vídeo recebido em H.264.

```sh
./video -in entrada.pcm -video clipe.mp4 listen
./video -in entrada.pcm -video clipe.mp4 call 5511999999999
```

No `listen`, chamadas de vídeo são atendidas com vídeo. Se a chamada começar só com áudio e o outro lado ligar a câmera, o vídeo é aceito na hora.

Assistir o vídeo recebido:

```sh
ffplay recebido.h264
```

## O que olhar no código

- `internal/session`: abre o banco, cria o `voip.Client` com `voip.New` antes do `Connect` e mostra o QR.
- `audio/main.go`: `Accept` e `CallDirect` com `voip.PCMAudio`, enviando e gravando quadros de 960 amostras (60 ms).
- `video/main.go`: `voip.VideoPipe` como fonte e destino de vídeo, `ffmpeg` gerando H.264 baseline, `AcceptVideo` quando o outro lado liga a câmera.
