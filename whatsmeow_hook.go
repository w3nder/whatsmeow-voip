package voip

import (
	"context"
	"errors"
	"reflect"
	"unsafe"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
)

var (
	ErrHookAfterConnect   = errors.New("voip: install the call hook before connecting whatsmeow")
	ErrHookLayoutChanged  = errors.New("voip: upstream whatsmeow node handler layout changed")
	ErrHookUnavailable    = errors.New("voip: upstream whatsmeow node handlers are unavailable")
	ErrHookMissingHandler = errors.New("voip: upstream whatsmeow has no call node handler")
)

var nodeHandlerType = reflect.TypeFor[func(context.Context, *waBinary.Node)]()

func InstallCallHook(wa *whatsmeow.Client, handle func(ctx context.Context, node *waBinary.Node) (ackOwned bool)) error {
	if wa == nil {
		return ErrNilWhatsmeowClient
	}
	if wa.IsConnected() {
		return ErrHookAfterConnect
	}
	handlers, err := whatsmeowNodeHandlers(wa)
	if err != nil {
		return err
	}
	key := reflect.ValueOf("call")
	current := handlers.MapIndex(key)
	if !current.IsValid() || current.IsNil() {
		return ErrHookMissingHandler
	}
	original := current.Convert(nodeHandlerType).Interface().(func(context.Context, *waBinary.Node))
	internals := wa.DangerousInternals()
	hook := func(ctx context.Context, node *waBinary.Node) {
		if !handle(ctx, node) {
			original(ctx, node)
			return
		}
		internals.DispatchEvent(whatsmeowCallEvent(node))
	}
	handlers.SetMapIndex(key, reflect.ValueOf(hook).Convert(handlers.Type().Elem()))
	return nil
}

func whatsmeowNodeHandlers(wa *whatsmeow.Client) (reflect.Value, error) {
	client := reflect.ValueOf(wa).Elem()
	if client.Kind() != reflect.Struct {
		return reflect.Value{}, ErrHookLayoutChanged
	}
	field := client.FieldByName("nodeHandlers")
	if !field.IsValid() ||
		!field.CanAddr() ||
		field.Kind() != reflect.Map ||
		field.Type().Key().Kind() != reflect.String ||
		field.Type().Elem().Kind() != reflect.Func ||
		!field.Type().Elem().ConvertibleTo(nodeHandlerType) ||
		!nodeHandlerType.ConvertibleTo(field.Type().Elem()) {
		return reflect.Value{}, ErrHookLayoutChanged
	}
	handlers := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	if handlers.IsNil() {
		return reflect.Value{}, ErrHookUnavailable
	}
	return handlers, nil
}
