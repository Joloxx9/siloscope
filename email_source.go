package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"time"
)

// Email can go out with Silo's own SMTP settings (EMAIL_SOURCE=silo, the
// default) or with the SMTP_* fields typed into Siloscope (manual). Silo's
// settings, password included, and the list of users with an address are
// copied into the settings table, so Siloscope can still email everyone while
// Silo is down.

const (
	settingSiloSMTP    = "email.silo_smtp"
	settingEmailUsers  = "email.users"
	siloEmailRefresh   = 6 * time.Hour
	siloEmailCallLimit = 10 * time.Second
)

func emailSource() string {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("EMAIL_SOURCE")), "manual") {
		return "manual"
	}
	return "silo"
}

// siloSMTP mirrors Silo's fork-only GET /api/v2/admin/email/smtp.
type siloSMTP struct {
	Enabled     bool   `json:"enabled"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Security    string `json:"security"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	FromAddress string `json:"from_address"`
	FromName    string `json:"from_name"`
}

func (settings siloSMTP) mailer() (*mailer, error) {
	if !settings.Enabled || settings.Host == "" || settings.FromAddress == "" {
		return nil, errors.New("email is off in Silo")
	}
	from, err := mail.ParseAddress(settings.FromAddress)
	if err != nil {
		return nil, fmt.Errorf("Silo sender address: %w", err)
	}
	from.Name = settings.FromName
	port := settings.Port
	if port == 0 {
		port = 587
	}
	security := strings.ToLower(settings.Security)
	if security == "" {
		security = "starttls"
	}
	return &mailer{host: settings.Host, port: port, security: security, username: settings.Username, password: settings.Password, from: *from}, nil
}

func (a *application) readSetting(ctx context.Context, key string) (string, time.Time) {
	if a.store == nil {
		return "", time.Time{}
	}
	var value string
	var updated int64
	if err := a.store.db.QueryRowContext(ctx, `SELECT value, updated_at FROM settings WHERE key = ?`, key).Scan(&value, &updated); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("read setting %s: %v", key, err)
		}
		return "", time.Time{}
	}
	return value, time.UnixMilli(updated)
}

func (a *application) writeSetting(ctx context.Context, key, value string) {
	if a.store == nil {
		return
	}
	if _, err := a.store.db.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, value, time.Now().UnixMilli()); err != nil {
		log.Printf("write setting %s: %v", key, err)
	}
}

// emailSetup is the mailer to use now and how it was found.
type emailSetup struct {
	mailer *mailer
	source string
	// note explains a missing mailer, or that a saved copy stands in for Silo.
	note string
}

// fetchSiloSMTP asks Silo for its SMTP settings. ok is false when Silo could
// not answer; a Silo without the fork endpoint answers 404.
func (a *application) fetchSiloSMTP(ctx context.Context) (siloSMTP, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, siloEmailCallLimit)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return siloSMTP{}, false, err
	}
	body, status, err := a.transcoderRequest(request, http.MethodGet, "/api/v2/admin/email/smtp", nil)
	if err != nil {
		return siloSMTP{}, false, err
	}
	if status == http.StatusNotFound {
		return siloSMTP{}, true, errors.New("this Silo cannot share its email settings")
	}
	if status != http.StatusOK {
		return siloSMTP{}, false, fmt.Errorf("Silo answered HTTP %d", status)
	}
	var settings siloSMTP
	if err := json.Unmarshal(body, &settings); err != nil {
		return siloSMTP{}, false, err
	}
	return settings, true, nil
}

// refreshSiloEmail copies Silo's SMTP settings when Silo answers. It keeps
// the saved copy when Silo is unreachable and removes it when Silo says email
// is off.
func (a *application) refreshSiloEmail(ctx context.Context) (siloSMTP, error) {
	settings, answered, err := a.fetchSiloSMTP(ctx)
	if !answered {
		return siloSMTP{}, err
	}
	if err == nil && settings.Enabled {
		encoded, _ := json.Marshal(settings)
		a.writeSetting(ctx, settingSiloSMTP, string(encoded))
		return settings, nil
	}
	if err == nil {
		a.writeSetting(ctx, settingSiloSMTP, "")
		return settings, nil
	}
	return siloSMTP{}, err
}

func (a *application) currentEmail(ctx context.Context) emailSetup {
	if emailSource() == "manual" {
		if a.mailer == nil {
			return emailSetup{source: "manual", note: "Wpisz serwer, nadawcę i login SMTP w Ustawienia → Połączenia → E-mail albo wybierz źródło „Silo”."}
		}
		return emailSetup{mailer: a.mailer, source: "manual"}
	}
	setup := emailSetup{source: "silo"}
	live, err := a.refreshSiloEmail(ctx)
	if err == nil {
		if m, mailerErr := live.mailer(); mailerErr == nil {
			setup.mailer = m
		} else {
			setup.note = "E-mail jest wyłączony w Silo. Włącz go w ustawieniach Silo albo wybierz ręczne dane w Ustawienia → Połączenia → E-mail."
		}
		return setup
	}
	log.Printf("Silo email settings: %v", err)
	saved, at := a.readSetting(ctx, settingSiloSMTP)
	var cached siloSMTP
	if saved == "" || json.Unmarshal([]byte(saved), &cached) != nil {
		setup.note = "Nie udało się pobrać ustawień e-mail z Silo, a zapisanej kopii jeszcze nie ma."
		return setup
	}
	m, mailerErr := cached.mailer()
	if mailerErr != nil {
		setup.note = "Zapisana kopia ustawień e-mail z Silo jest niepełna."
		return setup
	}
	setup.mailer = m
	setup.note = "Silo nie odpowiada; używam kopii ustawień e-mail z " + at.In(time.Local).Format("02.01.2006 15:04") + "."
	return setup
}

// recipientUsers lists Silo users with an address and keeps a copy for when
// Silo is down. fromCopy reports that the copy was used.
func (a *application) recipientUsers(ctx context.Context) (users []siloUser, fromCopy bool, err error) {
	users, err = a.emailUsers(ctx)
	if err == nil {
		encoded, _ := json.Marshal(users)
		a.writeSetting(ctx, settingEmailUsers, string(encoded))
		return users, false, nil
	}
	saved, _ := a.readSetting(ctx, settingEmailUsers)
	if saved == "" || json.Unmarshal([]byte(saved), &users) != nil {
		return nil, false, err
	}
	return users, true, nil
}

// keepSiloEmailCopy refreshes the saved copy at start and every few hours,
// so it exists before Silo ever goes down.
func (a *application) keepSiloEmailCopy() {
	if a.store == nil || emailSource() != "silo" {
		return
	}
	for {
		ctx := context.Background()
		if _, err := a.refreshSiloEmail(ctx); err != nil {
			log.Printf("Silo email settings: %v", err)
		}
		if _, _, err := a.recipientUsers(ctx); err != nil {
			log.Printf("Silo email users: %v", err)
		}
		time.Sleep(siloEmailRefresh)
	}
}
