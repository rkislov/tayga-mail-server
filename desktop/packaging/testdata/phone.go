package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
	"io"
	"log"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "tayga-sip")
	check(err)
	defer os.RemoveAll(dir)
	cfg := config.Default()
	st, err := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(dir, "db")}})
	check(err)
	defer st.Close()
	layer := auth.NewLayer(st, config.LDAPConfig{}, cfg.MFA, config.OIDCConfig{})
	hash, err := layer.Hasher.Hash("demo-local-only")
	check(err)
	tenant, err := st.CreateTenant(ctx, "demo")
	check(err)
	dom, err := st.CreateDomain(ctx, tenant.ID, "desktop.test")
	check(err)
	ms := mailstore.New(filepath.Join(dir, "mail"))
	realMail := os.Getenv("TAYGA_DESKTOP_MAIL_FIXTURE") == "1"
	for i, n := range []string{"101", "102", "103"} {
		name := []string{"anna", "boris", "maria"}[i]
		u, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: dom.ID, Email: name + "@desktop.test", LocalPart: name, DisplayName: []string{"Анна Орлова", "Борис Лесков", "Мария Соколова"}[i], Enabled: true, AuthSource: "local", PasswordHash: hash})
		check(err)
		if i == 0 {
			if realMail {
				dir, err := ms.EnsureFolder(u.Email, "INBOX")
				check(err)
				inbox, err := st.EnsureMailbox(ctx, u.ID, "INBOX", dir)
				check(err)
				raw := []byte("Message-ID: <action@desktop.test>\r\nSubject: Action test\r\nFrom: sender@desktop.test\r\n\r\nLocal test\r\n")
				file, n, err := ms.Deliver(u.Email, "INBOX", raw)
				check(err)
				_, err = st.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: file, Size: n, Subject: "Action test", FromAddr: "sender@desktop.test"})
				check(err)
			}
			wave := make([]byte, 44+48000)
			copy(wave, "RIFF")
			copy(wave[8:], "WAVEfmt ")
			copy(wave[36:], "data")
			for k, v := range map[int]uint32{4: 48036, 16: 16, 20: 65537, 24: 8000, 28: 16000, 32: 1048578, 40: 48000} {
				binary.LittleEndian.PutUint32(wave[k:], v)
			}
			for j := 0; j < 24000; j++ {
				binary.LittleEndian.PutUint16(wave[44+j*2:], uint16(int16(1500*math.Sin(float64(j)*0.3456)*math.Sin(float64(j)*math.Pi/8000))))
			}
			check(st.SaveSIPMedia(ctx, storage.SIPMedia{ID: storage.NewID(), TenantID: tenant.ID, Kind: "voicemail", UserID: u.ID, Caller: "102", Recipient: n, CreatedAt: time.Now().Unix(), Seconds: 3}, wave))
		}
		_, err = sipserver.Provision(ctx, st, u, n)
		check(err)
	}
	sip, err := sipserver.Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0", WebRTC: &config.SIPWebRTCConfig{Listen: "127.0.0.1:0"}}, "sip.test", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	check(err)
	defer sip.Close()

	srv := httpapi.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), st, layer, ms, nil, nil)
	srv.SetSIP(sip)
	api := srv.Handler()
	photo, err := os.ReadFile("desktop/assets/forest.jpg")
	check(err)
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if !realMail && strings.HasPrefix(path, "/api/v1/mail/") && !strings.HasPrefix(path, "/api/v1/mail/delegates") {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(path, "/mailboxes"):
				io.WriteString(w, `{"mailboxes":[{"id":"in","role":"inbox","unread":2},{"id":"out","role":"sent"},{"id":"draft","role":"drafts"},{"id":"project","name":"Проекты","unread":1},{"id":"team","name":"Команда (shared)","shared":true,"owner_email":"info@desktop.test"},{"id":"arch","role":"archive"},{"id":"spam","role":"junk"},{"id":"bin","role":"trash"}],"order":["in","out","project","draft"]}`)
			case strings.HasSuffix(path, "/messages"):
				if strings.Contains(path, "/in/") {
					io.WriteString(w, `{"total":2,"messages":[{"id":"img","subject":"Для коротких маршрутов","from":"Клуб путешествий","snippet":"Тест внешних картинок","internal_date":"2026-12-16T12:15:00Z"},{"id":"lake","subject":"Фотография с прогулки по тропе вдоль лесного озера в Карелии в минувшие выходные","from":"Борис Лесков","snippet":"Встроенная фотография"}]}`)
				} else {
					io.WriteString(w, `{"total":1,"messages":[{"id":"other","subject":"План на январь","from":"Анна Орлова","to":"Борис Лесков","snippet":"Предлагаю обсудить план"}]}`)
				}
			default:
				subject, body := "План на январь", "<p>Предлагаю обсудить план на следующей неделе.</p>"
				if strings.HasSuffix(path, "/img") {
					subject = "Для коротких маршрутов"
					body = `<h2>Прогулка у озера</h2><p>Тестовое письмо со ссылкой на картинку.</p><img alt="Лесная тропа" src="https://images.example.invalid/route.jpg">`
				}
				if strings.HasSuffix(path, "/lake") {
					subject = "Фотография с прогулки по тропе вдоль лесного озера в Карелии в минувшие выходные"
					body = `<img alt="Озеро" src="data:image/jpeg;base64,` + base64.StdEncoding.EncodeToString(photo) + `"><p>До встречи на следующей прогулке!</p>`
				}
				json.NewEncoder(w).Encode(map[string]string{"id": "demo", "subject": subject, "from": "Борис Лесков <boris@desktop.test>", "to": "Анна Орлова <anna@desktop.test>", "internal_date": "2026-12-16T12:15:00Z", "html": body})
			}
			return
		}
		api.ServeHTTP(w, r)
	})
	log.Println("listening")
	log.Fatal(http.ListenAndServe("127.0.0.1:38962", nil))
}
