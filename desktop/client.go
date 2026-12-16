package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const api = "/api/v1/"
const mm = "/api/v4/"

type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
}
type account struct {
	Origin, Email, ID string
	Tokens            tokens
	Verified          time.Time
}
type profile struct {
	ID, Email string
	Name      string `json:"display_name"`
	Used      int64  `json:"used_bytes"`
	Quota     int64  `json:"quota_bytes"`
	Features  map[string]bool
}
type client struct {
	ctx   context.Context
	http  *http.Client
	vault *vault
	account
	auth       sync.Mutex
	imageMu    sync.Mutex
	officeMu   sync.Mutex
	refreshing chan struct{}
	offline    bool
	onRetry    func(attempt int)
}

func normalize(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#\\") || (u.Path != "" && u.Path != "/") || u.Opaque != "" {
		return "", errors.New("Укажите адрес сервера без пути и параметров")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return "", errors.New("Требуется защищённый адрес HTTPS")
	}
	if p := u.Port(); p != "" {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 65535 {
			return "", errors.New("Проверьте порт")
		}
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}
func newClient(ctx context.Context, v *vault, a account) *client {
	return &client{ctx: ctx, refreshing: make(chan struct{}, 1), vault: v, account: a, http: &http.Client{Transport: transport, Timeout: requestBudget, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type statusError int

func (e statusError) Error() string {
	switch e {
	case 301, 302, 303, 307, 308:
		return "Сервер перенаправляет запросы. Укажите конечный адрес Тайги."
	case 502, 503, 504:
		return "Сервис временно недоступен. Повторите попытку позже."
	case 401:
		return "Проверьте данные для входа или войдите заново"
	case 403:
		return "Доступ запрещён сервером"
	case 404:
		return "Объект не найден"
	case 429:
		return "Слишком много запросов. Повторите позже"
	}
	return fmt.Sprintf("Сервер вернул код %d", e)
}

var noCache = errors.New("Нет сохранённой копии. Подключитесь к серверу")
var unavailable = errors.New("Не удалось связаться с сервером. Проверьте сеть и сертификат")

func (c *client) request(method, path string, in any, token string) ([]byte, error) {
	return c.requestContext(c.ctx, method, path, in, token)
}
func (c *client) requestContext(ctx context.Context, method, path string, in any, token string) ([]byte, error) {
	if c.offline {
		return nil, noCache
	}
	if file, ok := in.(*officeTransfer); ok {
		if !strings.HasPrefix(path, filesAPI+"/content?") || (method != "GET" && method != "PUT") || (method == "PUT" && !validOfficeTag(file.match)) {
			return nil, errors.New("Не удалось проверить версию файла")
		}
		return c.exchangeFile(ctx, method, path, file.data, token, file)
	}
	var body []byte
	if data, ok := in.(avatarBytes); ok && path == api+"me/avatar" && method == "PUT" {
		body = data
	} else if data, ok := in.(fileUpload); ok && method == "PUT" && strings.HasPrefix(path, filesAPI+"/content?") {
		body = data
	} else if in != nil {
		var err error
		body, err = json.Marshal(in)
		if err != nil {
			return nil, err
		}
	}
	return c.exchange(ctx, method, path, body, token)
}
func (c *client) login(email, password, challenge, code string) (string, error) {
	path := api + "auth/login"
	data := map[string]string{"email": email, "password": password}
	if challenge != "" {
		path = api + "auth/mfa/verify"
		data = map[string]string{"challenge": challenge, "code": code}
	}
	b, err := c.request("POST", path, data, "")
	if err != nil {
		return "", err
	}
	var r struct {
		Tokens    tokens
		Challenge string
		MFA       bool `json:"mfa_required"`
	}
	if challenge != "" {
		err = json.Unmarshal(b, &r.Tokens)
	} else {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		return "", errors.New("Проверьте адрес сервера Тайги")
	}
	if r.MFA && r.Challenge != "" {
		return r.Challenge, nil
	}
	if r.Tokens.Access == "" {
		return "", errors.New("Сервер не выдал сессию")
	}
	c.Tokens = r.Tokens
	return "", nil
}
func (c *client) scope(path string) string { return c.Origin + "\x00" + c.ID + "\x00" + path }
func (c *client) authorized(method, path string, in any) ([]byte, error) {
	return c.authorizedContext(c.ctx, method, path, in)
}
func (c *client) authorizedContext(ctx context.Context, method, path string, in any) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.auth.Lock()
	before := c.Tokens.Access
	c.auth.Unlock()
	b, e := c.requestContext(ctx, method, path, in, before)
	if e != statusError(401) {
		return b, e
	}
	token, err := c.refresh(ctx, before)
	if err != nil {
		return nil, err
	}
	return c.requestContext(ctx, method, path, in, token)
}

// Serialize token rotation without holding the account lock during network I/O.
// An expiring call can abandon its wait for another goroutine's refresh.
func (c *client) refresh(ctx context.Context, before string) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case c.refreshing <- struct{}{}:
	}
	defer func() { <-c.refreshing }()
	c.auth.Lock()
	pair := c.Tokens
	c.auth.Unlock()
	if before != pair.Access {
		return pair.Access, nil
	}
	if pair.Refresh == "" {
		return "", statusError(401)
	}
	raw, err := c.requestContext(ctx, "POST", api+"auth/token", map[string]string{"grant_type": "refresh_token", "refresh_token": pair.Refresh}, "")
	if err != nil {
		return "", err
	}
	var fresh tokens
	if json.Unmarshal(raw, &fresh) != nil || fresh.Access == "" {
		return "", statusError(401)
	}
	if fresh.Refresh == "" {
		fresh.Refresh = pair.Refresh
	}
	c.auth.Lock()
	defer c.auth.Unlock()
	if err := c.ctx.Err(); err != nil {
		return "", err
	}
	c.Tokens = fresh
	if c.ID != "" {
		if err := c.vault.save("session", c.account); err != nil {
			return "", err
		}
	}
	return fresh.Access, nil
}
func (c *client) verify() (profile, error) {
	var p profile
	b, err := c.authorized("GET", api+"me", nil)
	if err != nil {
		return p, err
	}
	if json.Unmarshal(b, &p) != nil || p.ID == "" || p.Email == "" || c.ID != "" && c.ID != p.ID {
		return p, errors.New("Профиль на сервере изменился. Войдите заново")
	}
	if err := c.ctx.Err(); err != nil {
		return p, err
	}
	c.ID = p.ID
	c.Email = p.Email
	c.Verified = time.Now()
	if err = c.vault.save(c.scope("profile"), p); err != nil {
		return p, err
	}
	return p, c.vault.save("session", c.account)
}
func (c *client) useOffline() (profile, error) {
	var p profile
	age := time.Since(c.Verified)
	if c.ID == "" || age < 0 || age > 8*time.Hour {
		return p, errors.New("Для открытия локальных данных нужен повторный вход")
	}
	if err := c.vault.load(c.scope("profile"), &p); err != nil || p.ID != c.ID {
		return profile{}, noCache
	}
	c.offline = true
	return p, nil
}
func (c *client) call(method, path string, in, out any) error {
	return c.callContext(c.ctx, method, path, in, out)
}
func (c *client) callContext(ctx context.Context, method, path string, in, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := c.scope(path)
	if c.offline {
		if method != "GET" || !c.cacheValid() {
			return noCache
		}
		if err := c.vault.load(id, out); err != nil {
			return noCache
		}
		return nil
	}
	b, e := c.authorizedContext(ctx, method, path, in)
	if e != nil {
		if e == statusError(403) || e == statusError(404) {
			_ = c.vault.forget(id)
		}
		return e
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return errors.New("Некорректный ответ сервера")
		}
	}
	if method == "GET" && out != nil {
		return c.vault.put(id, b)
	}
	return nil
}
func (c *client) get(path string, out any) error { return c.call("GET", path, nil, out) }

func (c *client) cacheValid() bool {
	age := time.Since(c.Verified)
	return age >= 0 && age <= 8*time.Hour && c.ctx.Err() == nil
}
