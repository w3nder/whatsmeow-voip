# Guia de uso

## Criando o cliente

O cliente de chamadas precisa ser criado **antes** de `wa.Connect()`, porque ele registra o tratamento das stanzas `<call>` do whatsmeow.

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

Se `voip.New` for chamado depois do `Connect`, ele devolve `voip.ErrHookAfterConnect`.

Os logs da biblioteca saem pelo `slog`. Para escolher o logger:

```go
voip.SetLogger(slog.Default())
```

## Mídia

### Áudio

O áudio é PCM 16 bits, 16 kHz, mono, em quadros de 960 amostras (60 ms). `voip.PCMAudio` serve ao mesmo tempo de microfone e de alto-falante:

```go
audio := voip.NewPCMAudio(8, 8)

go voip.StreamPCM16(ctx, microfone, audio)
go voip.DrainPCM16(ctx, audio, altoFalante)
```

`StreamPCM16` lê de um `io.Reader` e `DrainPCM16` escreve num `io.Writer`, ambos em PCM s16le. Quem lê de arquivo precisa respeitar o tempo real, enviando um quadro a cada 60 ms; veja [examples/internal/callio](../examples/internal/callio/callio.go).

Também dá para trabalhar quadro a quadro com `WriteFrame`/`ReadFrame` (`[]int16`) ou `WriteFloat32`/`ReadFloat32` (`[]float32`).

### Vídeo

O vídeo é H.264 Annex B, um access unit por envio. `voip.VideoPipe` serve de fonte e de destino:

```go
video := voip.NewVideoPipe(media.VideoClockRate/20, false)

video.SendAccessUnit(ctx, accessUnit)
frame, err := video.Receive(ctx)
```

O primeiro argumento é o passo do timestamp RTP por quadro (90000 dividido pelo FPS). O app do WhatsApp espera H.264 baseline, nível 3.1, com SPS/PPS repetidos em cada keyframe. O [exemplo de vídeo](../examples/video/ffmpeg.go) mostra os parâmetros do ffmpeg.

### Opções da chamada

```go
opts := voip.CallOptions{
	AudioSource: audio,
	AudioSink:   audio,
	VideoSource: video,
	VideoSink:   video,
}
```

Deixe `VideoSource` e `VideoSink` vazios para chamadas só de áudio. Para usar Opus no lugar do MLow, passe `EncodedSource`, `EncodedSink` e `EncodedFormat` com quadros já codificados; o `cmd/voipcli` mostra como.

## Fazendo uma chamada

```go
peer, err := voip.ParseTarget("+5511999999999")
if err != nil {
	return err
}
handle, err := calls.CallDirect(ctx, peer, opts)
if err != nil {
	return err
}
<-handle.Ended()
```

`ParseTarget` aceita número com ou sem `+`, JID de usuário (`@s.whatsapp.net`), LID (`@lid`) ou grupo (`@g.us`). Com `VideoSource` e `VideoSink` preenchidos, a chamada já sai como chamada de vídeo.

## Atendendo uma chamada

```go
calls.OnIncomingOffer(wa, func(call *signaling.IncomingCall) {
	go func() {
		handle, err := calls.Accept(ctx, call, voip.AcceptOptions{CallOptions: opts})
		if err != nil {
			calls.Reject(ctx, call)
			return
		}
		<-handle.Ended()
	}()
})
```

A oferta em `call.Action.(signaling.OfferAction)` traz `IsVideo`, para saber se a chamada é de vídeo.

O callback roda dentro do despacho de eventos do whatsmeow, então o atendimento deve ir para outra goroutine. Os outros eventos de chamada (`*signaling.IncomingCall` com `TerminateAction`, `*signaling.MissedCall` etc.) chegam por `wa.AddEventHandler`.

Para recusar, use `calls.Reject(ctx, call)`.

## Desligando

```go
term := handle.Terminate(ctx)
if term.Kind == voip.CallTerminationLocalOnly {
	log.Println("o outro lado não confirmou:", term.Err)
}
```

`handle.Ended()` fecha quando a chamada termina por qualquer lado.

## Eventos da chamada

```go
events := handle.TakeEvents()
for evt := range events.All(ctx) {
	switch e := evt.(type) {
	case engine.MediaConnectedEvent:
	case engine.PeerVideoStateChangedEvent:
		if e.UpgradeToken != nil {
			handle.AcceptVideo(ctx, *e.UpgradeToken, video, video)
		}
	case engine.PeerMuteChangedEvent:
	case engine.VideoKeyframeNeededEvent:
	case engine.GroupUpdatedEvent:
	case engine.ReactionEvent:
	case engine.ClosedEvent:
	}
}
```

`TakeEvents` só pode ser chamado uma vez por chamada; as chamadas seguintes devolvem `nil`.

## Controles durante a chamada

| Ação | Método |
| --- | --- |
| Mudo | `SetMuted`, `IsMuted` |
| Ligar, pausar e retomar o vídeo | `StartVideo`, `StopVideo`, `ResumeVideo` |
| Aceitar a câmera do outro lado | `AcceptVideo` |
| Pedir keyframe ao outro lado | `RequestPeerKeyframe` |
| Orientação do vídeo | `SetVideoOrientation` |
| Reações e mão levantada | `SendReaction`, `SetHandRaised` |
| Compartilhar tela | `StartScreenShare`, `StopScreenShare` |
| Estado | `Phase`, `IsVideo`, `IsGroup`, `MediaConnected`, `MediaStats`, `VideoStates` |
| Encerrar | `Terminate`, `HangupLocal` |
