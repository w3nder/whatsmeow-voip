# whatsmeow-voip

[![Go Reference](https://pkg.go.dev/badge/github.com/w3nder/whatsmeow-voip.svg)](https://pkg.go.dev/github.com/w3nder/whatsmeow-voip)
[![CI](https://github.com/w3nder/whatsmeow-voip/actions/workflows/ci.yml/badge.svg)](https://github.com/w3nder/whatsmeow-voip/actions/workflows/ci.yml)

Chamadas de voz e vídeo do WhatsApp em Go, rodando sobre o [whatsmeow](https://github.com/tulir/whatsmeow).

É um porte completo da pilha de VoIP do [whatsapp-rust](https://github.com/oxidezap/whatsapp-rust): sinalização, SRTP, relay, codec MLow, Opus, H.264, chamadas em grupo e links de chamada. O comportamento é conferido byte a byte contra o Rust por testes de vetores conhecidos.

## Recursos

- Fazer, receber, recusar e desligar chamadas 1:1
- Áudio com MLow (o codec do app) ou Opus
- Vídeo H.264, incluindo ligar e desligar a câmera no meio da chamada
- Mudo, reações, mão levantada e compartilhamento de tela
- Chamadas em grupo, chamadas vinculadas a um grupo e links de chamada com sala de espera
- Eventos do whatsmeow (`events.CallOffer`, `events.CallTerminate` etc.) continuam chegando normalmente

## Requisitos

- Go 1.26 ou mais novo
- cgo com a libopus e o `pkg-config`

| Sistema | Instalação |
| --- | --- |
| macOS | `brew install opus pkg-config` |
| Debian/Ubuntu | `apt-get install libopus-dev pkg-config` |
| Alpine | `apk add opus-dev pkgconf` |

O codec MLow é Go puro. A libopus é usada nas chamadas Opus e no modo de escape do MLow.

## Instalação

```sh
go get github.com/w3nder/whatsmeow-voip
```

## Uso rápido

```go
wa := whatsmeow.NewClient(device, logger)

calls, err := voip.New(wa, voip.Options{})
if err != nil {
	return err
}
if err := wa.Connect(); err != nil {
	return err
}

audio := voip.NewPCMAudio(8, 8)
opts := voip.CallOptions{AudioSource: audio, AudioSink: audio}

peer, _ := voip.ParseTarget("5511999999999")
handle, err := calls.CallDirect(ctx, peer, opts)
if err != nil {
	return err
}
<-handle.Ended()
```

Para atender:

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

`voip.New` precisa ser chamado antes de `wa.Connect()`. O áudio é PCM 16 bits, 16 kHz, mono, em quadros de 960 amostras (60 ms).

O guia completo está em [docs/guide.md](docs/guide.md).

## Exemplos

| Exemplo | O que mostra |
| --- | --- |
| [examples/audio](examples/audio) | Atender e fazer chamadas de voz, enviando e gravando áudio |
| [examples/video](examples/video) | Chamadas de vídeo com ffmpeg, aceitando a câmera ligada no meio da chamada |
| [cmd/voipcli](cmd/voipcli) | Porte do CLI do whatsapp-rust, com todos os modos de áudio e vídeo |

Veja [examples/README.md](examples/README.md) para rodar.

## Documentação

- [Guia de uso](docs/guide.md): cliente, mídia, chamadas, eventos e controles
- [Chamadas em grupo e links](docs/group-calls.md)
- [Arquitetura](docs/architecture.md): pacotes e integração com o whatsmeow
- [CLI](docs/cli.md): `voipcli` e suas variáveis de ambiente
- [Migração do meowcaller](docs/gateway.md): passo a passo para o whatsmeow-gateway

## Testes

```sh
go test -race ./...
(cd examples && go vet ./...)
(cd cmd/voipcli && go test -race ./...)
```

## Créditos

Porte do VoIP do [whatsapp-rust](https://github.com/oxidezap/whatsapp-rust), de João Lucas de Oliveira Lopes, sob licença MIT.

## Licença

[MIT](LICENSE)
