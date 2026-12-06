# voipcli

`cmd/voipcli` é o porte do `examples/voip-cli` do whatsapp-rust. É um módulo Go separado, para que o SQLite e o QR no terminal não entrem no `go.mod` da biblioteca.

No lugar do microfone e do alto-falante, o áudio entra e sai como arquivo PCM 16 bits, 16 kHz, mono.

## Compilar

```sh
cd cmd/voipcli
go build -o voipcli .
```

## Comandos

```sh
./voipcli listen                       # recusa toda chamada recebida
./voipcli listen accept                # atende sozinho
./voipcli listen accept --video        # atende com vídeo
./voipcli call 5511999999999           # liga para um número ou JID
./voipcli call 5511999999999 --video   # chamada de vídeo
./voipcli loopback                     # codifica e decodifica localmente, sem rede
./voipcli loopback --video
```

Na primeira execução aparece um QR no terminal. Escaneie em WhatsApp > Aparelhos conectados. A sessão fica em `whatsapp.db`, na pasta atual.

Durante a chamada, com o terminal livre, `v` + Enter liga ou desliga o vídeo (ou aceita a câmera do outro lado) e `q` + Enter desliga.

## Variáveis de ambiente

| Variável | Conteúdo |
| --- | --- |
| `WA_PCM_INPUT` | PCM enviado na chamada. `-` lê do stdin. Sem ela, o áudio também vem do stdin |
| `WA_PCM_OUTPUT` | PCM recebido. `-` escreve no stdout. `{call}` no nome vira o id da chamada |
| `WA_AUDIO_CODEC` | `mlow` (padrão), `opus` ou `opus-pt111` |
| `WA_AUDIO_PROFILE` | Com `opus`: `native` (padrão), `rfc7587` ou `mlow` |
| `WA_VIDEO_INPUT` | `testsrc`, um arquivo, uma URL ou o nome da webcam. Sem ela, usa a webcam padrão |
| `WA_VIDEO_SINK` | `window` (padrão, abre o `ffplay`), `file` (grava `wa-video-<id>.h264`) ou `none` |
| `WA_VIDEO_SIZE` | Resolução enviada, padrão `1280x720` |
| `WA_VIDEO_FPS` | Quadros por segundo enviados, padrão `20` |
| `WA_VIDEO_BITRATE_KBPS` | Taxa do vídeo enviado, padrão `1980` |
| `WA_VIDEO_SINK_FPS` | Quadros por segundo da janela, padrão `15` |

O vídeo precisa do `ffmpeg` (e do `ffplay` para a janela).

## Exemplo

```sh
ffmpeg -i fala.wav -f s16le -ac 1 -ar 16000 fala.pcm
WA_PCM_INPUT=fala.pcm WA_PCM_OUTPUT=resposta-{call}.pcm ./voipcli call 5511999999999
ffplay -f s16le -ar 16000 -ch_layout mono resposta-<id>.pcm
```
