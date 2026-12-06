# whatsmeow-voip

Chamadas de voz e vídeo do WhatsApp em Go puro, integradas ao [whatsmeow](https://github.com/tulir/whatsmeow).

```
go get github.com/w3nder/whatsmeow-voip
```

## Requisitos

O áudio Opus usa a libopus por cgo (`#cgo pkg-config: opus`), então o build precisa de `CGO_ENABLED=1`, da libopus e do `pkg-config`:

- macOS: `brew install opus pkg-config`
- Debian/Ubuntu: `apt-get install libopus-dev pkg-config` (em runtime basta a `libopus0`)
- Alpine: `apk add opus-dev pkgconf`. Para um binário totalmente estático, compile a libopus com `--enable-static`; veja [docs/gateway.md](docs/gateway.md#8-dockerfile).

Ela é usada nas chamadas Opus padrão e no escape CELT das chamadas MLOW. O codec MLOW é Go puro.

## Criando o cliente

O cliente VoIP precisa ser criado **antes** de `wa.Connect()`, pois ele registra o handler de stanzas `<call>`.

```go
import (
	"go.mau.fi/whatsmeow"
	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

wa := whatsmeow.NewClient(device, logger)
calls, err := voip.New(wa, voip.Options{})
if err != nil {
	return err
}
if err := wa.Connect(); err != nil {
	return err
}
```

Eventos de sinalização (`*signaling.IncomingCall`) chegam pelos handlers normais do whatsmeow (`wa.AddEventHandler`).

## Mídia

Áudio é PCM mono 16 kHz em quadros de 960 amostras (60 ms). `PCMAudio` serve como fonte e destino:

```go
audio := voip.NewPCMAudio(8, 8)

go voip.StreamPCM16(ctx, microfone, audio)
go voip.DrainPCM16(ctx, audio, altoFalante)
```

Também é possível trabalhar quadro a quadro com `WriteFrame`/`ReadFrame` (int16) ou `WriteFloat32`/`ReadFloat32`.

Vídeo é H.264 Annex B, um access unit por chamada:

```go
video := voip.NewVideoPipe(3000, false)

video.SendAccessUnit(ctx, accessUnit)
frame, err := video.Receive(ctx)
```

As opções de mídia vão em `voip.CallOptions`:

```go
opts := voip.CallOptions{
	AudioSource: audio,
	AudioSink:   audio,
	VideoSource: video,
	VideoSink:   video,
}
```

Deixe `VideoSource`/`VideoSink` vazios para chamadas só de áudio.

## Fazendo uma chamada

```go
peer, err := voip.ParseTarget("+5511999999999")
handle, err := calls.CallDirect(ctx, peer, opts)
if err != nil {
	return err
}
<-handle.Ended()
```

## Atendendo uma chamada

```go
calls.OnIncomingOffer(wa, func(call *signaling.IncomingCall) {
	handle, err := calls.Accept(ctx, call, voip.AcceptOptions{CallOptions: opts})
	if err != nil {
		calls.Reject(ctx, call)
		return
	}
	_ = handle
})
```

Para recusar, use `calls.Reject(ctx, call)`. Para desligar, `handle.Terminate(ctx)`.

## Eventos da chamada

```go
events := handle.TakeEvents()
for {
	evt, err := events.Recv(ctx)
	if err != nil {
		break
	}
	switch e := evt.(type) {
	case engine.MediaConnectedEvent:
	case engine.PeerVideoStateChangedEvent:
		if e.UpgradeToken != nil {
			handle.AcceptVideo(ctx, *e.UpgradeToken, video, video)
		}
	case engine.VideoKeyframeNeededEvent:
	case engine.GroupUpdatedEvent:
	case engine.ReactionEvent:
	case engine.ClosedEvent:
	}
}
```

Durante a chamada:

- `handle.StartVideo`, `handle.StopVideo`, `handle.ResumeVideo`, `handle.SetVideoOrientation`
- `handle.SetMuted`
- `handle.SendReaction`, `handle.SetHandRaised`
- `handle.StartScreenShare`, `handle.StopScreenShare`
- `handle.Phase`, `handle.IsVideo`, `handle.IsGroup`, `handle.MediaStats`

## Chamadas em grupo

Com uma lista de participantes:

```go
handle, err := calls.GroupCall(ctx, []types.JID{a, b}, voip.GroupCallOptions{CallOptions: opts})
```

Vinculada a um grupo do WhatsApp:

```go
group, _ := types.ParseJID("120363000000000000@g.us")
handle, err := calls.GroupBoundCall(ctx, group, opts)
```

Controles de grupo: `handle.InviteParticipant`, `handle.RingParticipant`, `handle.SetApprovalRequired`, `handle.AdmitWaitingUser`, `handle.DenyWaitingUser` e `handle.GroupState()`.

## Links de chamada

```go
link, err := calls.CreateCallLink(ctx, signaling.CallLinkVideo)
fmt.Println(link.URL())

preview, err := calls.PreviewCallLink(ctx, link.URL(), signaling.CallLinkVideo)

handle, err := calls.JoinCallLinkCall(ctx, link.URL(), signaling.CallLinkVideo, opts)
```

Se o link exigir aprovação, a chamada fica na fase `CallPhaseWaitingRoom` até um administrador admitir a entrada.

## Exemplos

A pasta `examples/` tem dois programas curtos, um de áudio e um de vídeo, feitos para servir de modelo de uso da lib. Eles ficam num módulo Go separado, como o CLI. Veja `examples/README.md`.

## CLI de exemplo

`cmd/voipcli` é um módulo Go separado (`github.com/w3nder/whatsmeow-voip/cmd/voipcli`), para que as dependências dele (SQLite e QR no terminal) não entrem no `go.mod` da biblioteca. Ele é um porte do `examples/voip-cli` do whatsapp-rust. Em vez de microfone, alto-falante e janela de vídeo, usa arquivos PCM/H.264 crus, stdin ou stdout.

```
cd cmd/voipcli
go build -o voipcli .

./voipcli listen                  # recusa toda chamada recebida
./voipcli listen accept           # atende automaticamente
./voipcli listen accept --video   # atende com vídeo (--video já implica accept)
./voipcli call 5511999999999      # liga para um número ou JID
./voipcli call 5511999999999 --video
./voipcli loopback                # PCM -> MLOW -> SRTP -> MLOW -> PCM, sem rede
```

Na primeira execução o QR de pareamento aparece no terminal (stderr). Escaneie-o em WhatsApp > Dispositivos conectados. A sessão fica em `whatsapp.db`, no diretório atual (SQLite puro Go, `modernc.org/sqlite`), e é reaproveitada nas execuções seguintes.

Mídia por variáveis de ambiente:

| Variável | Conteúdo |
| --- | --- |
| `WA_PCM_INPUT` | PCM s16le mono 16 kHz enviado na chamada; `-` lê do stdin; vazio não envia áudio |
| `WA_PCM_OUTPUT` | PCM recebido; `-` escreve no stdout; `{call}` no caminho vira o id da chamada |
| `WA_VIDEO_INPUT` | arquivo H.264 Annex B enviado em loop a 30 fps (exige `--video`) |
| `WA_VIDEO_OUTPUT` | H.264 Annex B recebido; aceita `{call}` |
| `WA_AUDIO_CODEC` | `mlow` (padrão) ou `opus` |
| `WA_AUDIO_PROFILE` | com `opus`: `native` (padrão, também `standard`/`pt120`) |

Por exemplo, para tocar um arquivo e gravar a resposta:

```
ffmpeg -i fala.wav -f s16le -ac 1 -ar 16000 fala.pcm
WA_PCM_INPUT=fala.pcm WA_PCM_OUTPUT=resposta-{call}.pcm ./voipcli call 5511999999999
ffplay -f s16le -ac 1 -ar 16000 resposta-<id-da-chamada>.pcm
```

Durante uma chamada, com o stdin em um terminal (e sem `WA_PCM_INPUT=-`), há comandos de uma tecla seguidos de Enter: `v` liga ou desliga o vídeo (ou aceita o pedido de vídeo do outro lado) e `q` desliga.

## Usando no whatsmeow-gateway

O passo a passo para trocar o meowcaller por esta biblioteca no `whatsmeow-gateway` está em [docs/gateway.md](docs/gateway.md). Ele inclui o `caller.go` completo, as mudanças no `client.go` e no `recorder.go`, e os Dockerfiles com libopus.

## Testes

```
go test ./...
(cd cmd/voipcli && go test ./...)
```
