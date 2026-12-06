# Chamadas em grupo e links

## Chamada com uma lista de pessoas

```go
handle, err := calls.GroupCall(ctx, []types.JID{a, b}, voip.GroupCallOptions{CallOptions: opts})
```

## Chamada vinculada a um grupo do WhatsApp

```go
group, _ := types.ParseJID("120363000000000000@g.us")
handle, err := calls.GroupBoundCall(ctx, group, opts)
```

## Controles de grupo

| Ação | Método |
| --- | --- |
| Convidar ou tocar para alguém | `InviteParticipant`, `RingParticipant` |
| Sala de espera | `SetApprovalRequired`, `AdmitWaitingUser`, `DenyWaitingUser` |
| Participantes e estado | `GroupState` |

Mudanças de participantes chegam como `engine.GroupUpdatedEvent` em `handle.TakeEvents()`.

Para entrar numa chamada em grupo recebida, use `calls.Accept` como numa chamada 1:1. Convites de grupo têm também `calls.PreacceptGroupInvite` e `calls.AcceptGroupInvite`.

## Links de chamada

```go
link, err := calls.CreateCallLink(ctx, signaling.CallLinkVideo)
fmt.Println(link.URL())

preview, err := calls.PreviewCallLink(ctx, link.URL(), signaling.CallLinkVideo)

handle, err := calls.JoinCallLinkCall(ctx, link.URL(), signaling.CallLinkVideo, opts)
```

Se o link exigir aprovação, a chamada fica na fase `signaling.CallPhaseWaitingRoom` até um administrador admitir a entrada.
