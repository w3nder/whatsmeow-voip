package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waLog "go.mau.fi/whatsmeow/util/log"
	"modernc.org/sqlite"

	voip "github.com/w3nder/whatsmeow-voip"
)

const driver = "sqlite3"

func init() {
	sql.Register(driver, &sqlite.Driver{})
}

type Session struct {
	WA    *whatsmeow.Client
	Calls *voip.Client
	store *sqlstore.Container
}

func Open(ctx context.Context, dbPath string) (*Session, error) {
	dsn := "file:" + dbPath + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	container, err := sqlstore.New(ctx, driver, dsn, waLog.Noop)
	if err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		_ = container.Close()
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	wa := whatsmeow.NewClient(device, waLog.Noop)
	calls, err := voip.New(wa, voip.Options{})
	if err != nil {
		_ = container.Close()
		return nil, err
	}
	s := &Session{WA: wa, Calls: calls, store: container}
	if wa.Store.ID == nil {
		qr, err := wa.GetQRChannel(ctx)
		if err != nil {
			_ = container.Close()
			return nil, err
		}
		go showQR(qr)
	}
	if err := wa.Connect(); err != nil {
		_ = container.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) WaitLoggedIn(ctx context.Context) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for !s.WA.IsLoggedIn() {
		select {
		case <-ctx.Done():
			return errors.New("not logged in")
		case <-ticker.C:
		}
	}
	return nil
}

func (s *Session) Close() {
	s.WA.Disconnect()
	_ = s.store.Close()
}

func showQR(qr <-chan whatsmeow.QRChannelItem) {
	for item := range qr {
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			slog.Info("escaneie o QR em WhatsApp > Aparelhos conectados")
			qrterminal.GenerateHalfBlock(item.Code, qrterminal.L, os.Stderr)
		case whatsmeow.QRChannelEventError:
			slog.Error("pareamento falhou", "error", item.Error)
		default:
			slog.Info("pareamento", "event", item.Event)
		}
	}
}
