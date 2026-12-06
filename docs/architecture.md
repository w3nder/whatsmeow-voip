# Arquitetura

## Origem

A biblioteca é um porte da pilha de VoIP do [whatsapp-rust](https://github.com/oxidezap/whatsapp-rust). A divisão em pacotes segue a do Rust, com as dependências ajustadas para evitar ciclos de import em Go:

| Rust | Go |
| --- | --- |
| `wacore/src/voip` | `engine`, `media`, `srtp`, `sframe`, `stun`, `h264`, `mlow`, `warp`, `opuspkt` |
| `wacore/src/voip_control` | `engine` (registro e controle), `relay`, `transport` |
| `wacore/src/stanza/call.rs`, `group_call.rs` | `signaling` |
| `src/voip`, `src/client/voip.rs`, `src/handlers/call.rs` | pacote raiz `voip` |
| `examples/voip-cli` | `cmd/voipcli` |

Os testes usam os mesmos vetores do Rust (`testdata/kats.json` e `testdata/mlow`) e conferem a saída byte a byte.

## Pacotes

| Pacote | Função |
| --- | --- |
| `voip` (raiz) | API pública: cliente, chamadas, atendimento, grupos, links e integração com o whatsmeow |
| `engine` | Motor da chamada sem I/O, registro de chamadas, eventos, filas de mídia |
| `signaling` | Montagem e leitura das stanzas `<call>`, estados de chamada e de grupo |
| `transport` | Transporte UDP com o relay, com DTLS e SCTP próprios em `transport/internal` |
| `relay` | Leitura dos endpoints de relay e medição de latência |
| `media` | RTP, RTCP, FEC, demux e formatos de áudio |
| `srtp` | SRTP fim a fim e salto a salto |
| `sframe` | SFrame das chamadas em grupo |
| `stun` | STUN e SSRC |
| `mlow` | Codec MLow, em Go puro |
| `opus` | Ligação com a libopus por cgo |
| `opuspkt` | Leitura de pacotes Opus |
| `h264` | Divisão de access units e detecção de keyframes |
| `warp` | Tags WARP |
| `appdata` | Reações pelo canal de dados |
| `stats` | Estatísticas e saúde da mídia |

## Integração com o whatsmeow

O whatsmeow não tem uma forma pública de receber a stanza `<call>` inteira nem de controlar o ack que ele envia para ela. Sem isso, o upgrade para vídeo é desfeito pelo outro lado depois de alguns segundos e o recibo de toque não é enviado.

Por isso `voip.New` instala um gancho no tratamento de `<call>` do whatsmeow (`whatsmeow_hook.go`, o único arquivo que usa `reflect` e `unsafe`):

- Stanzas que a biblioteca não trata seguem para o handler original do whatsmeow.
- Nas que ela trata, os eventos `events.Call*` são montados da mesma forma que o whatsmeow faria (`whatsmeow_call_events.go`) e despachados com `DispatchEvent`. Quem já escuta esses eventos não percebe diferença.
- Se uma versão nova do whatsmeow mudar a estrutura interna, `voip.New` falha com `ErrHookLayoutChanged` em vez de seguir com comportamento errado.

O restante usa só a API pública do whatsmeow, incluindo `DangerousInternals()`.
