# Contribuindo

## Ambiente

- Go 1.26 ou mais novo
- libopus e `pkg-config` (veja o [README](README.md#requisitos))
- `ffmpeg`, para os testes manuais de vídeo

O repositório tem três módulos Go:

| Módulo | Pasta |
| --- | --- |
| Biblioteca | raiz |
| Exemplos | `examples/` |
| CLI | `cmd/voipcli/` |

Os dois últimos usam `replace` para apontar para a biblioteca local.

## Antes de abrir um pull request

```sh
gofmt -l .
go vet ./...
go test -race ./...
(cd examples && go vet ./... && go build ./...)
(cd cmd/voipcli && go vet ./... && go test -race ./...)
```

## Regras

- O comportamento segue o whatsapp-rust. Uma mudança de protocolo deve apontar o trecho correspondente no Rust e vir com teste.
- Testes de codec e criptografia comparam com os vetores em `testdata/`. Não altere os vetores para fazer um teste passar.
- Código sem comentários: nomes claros no lugar de explicações.
- `reflect` e `unsafe` só em `whatsmeow_hook.go`.
- Nada de acesso a internals de outras bibliotecas fora desse arquivo.
