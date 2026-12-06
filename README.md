# whatsmeow-voip

Chamadas de voz e vídeo do WhatsApp em Go puro, integradas ao [whatsmeow](https://github.com/tulir/whatsmeow).

```
go get github.com/w3nder/whatsmeow-voip
```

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
handle, err := calls.GroupBoundCall(ctx, group, nil, opts)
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

## Testes

```
go test ./...
```
