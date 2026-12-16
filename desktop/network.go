package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	appVersion    = "0.1.15"
	requestBudget = 20 * time.Second
	signInBudget  = 45 * time.Second
)

// Keep the OS trust store, proxy and route. Bound individual connection
// attempts separately from the time allowed for network recovery.
var transport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSHandshakeTimeout = 6 * time.Second
	t.DialContext = (&net.Dialer{Timeout: 6 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return t
}()

type connectionError struct {
	message string
	cause   error
}

func (e *connectionError) Error() string     { return e.message }
func (e *connectionError) Unwrap() error     { return e.cause }
func (e *connectionError) Is(err error) bool { return err == unavailable }

func disconnected(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func connectionFailure(err error, handshake bool) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var host x509.HostnameError
	var expired x509.CertificateInvalidError
	var untrusted x509.UnknownAuthorityError
	var network net.Error
	var msg string
	switch {
	case errors.As(err, &host):
		msg = "Сертификат выдан для другого адреса. Проверьте имя сервера."
	case errors.As(err, &expired) && expired.Reason == x509.Expired:
		msg = "Проверьте дату компьютера и срок действия сертификата сервера."
	case errors.As(err, &cert) || errors.As(err, &untrusted):
		msg = "Система не доверяет сертификату сервера. Обратитесь к администратору."
	case errors.As(err, &dns):
		msg = "Не удалось найти сервер через DNS. Проверьте адрес и подключение к сети."
	case errors.As(err, &network) && network.Timeout():
		msg = "Сервер не ответил вовремя. Повторите попытку."
		if handshake {
			msg = "Истекло время установки защищённого соединения. Повторите попытку."
		}
	case errors.Is(err, syscall.ECONNREFUSED):
		msg = "Сервер отклонил соединение. Проверьте адрес и порт."
	case disconnected(err):
		msg = "Соединение оборвалось до получения ответа от сервера."
		if handshake {
			msg = "Защищённое соединение прервано до отправки запроса. Повторите попытку."
		}
	case handshake:
		msg = "Не удалось установить защищённое соединение. Проверьте адрес и настройки TLS."
	default:
		msg = "Не удалось подключиться к серверу. Проверьте сеть и доступ к серверу."
	}
	return &connectionError{msg, err}
}

func (c *client) exchange(parent context.Context, method, path string, body []byte, token string) ([]byte, error) {
	return c.exchangeFile(parent, method, path, body, token, nil)
}

func (c *client) exchangeFile(parent context.Context, method, path string, body []byte, token string, file *officeTransfer) ([]byte, error) {
	budget, attempts := requestBudget, 3
	switch path {
	case api + "auth/login", api + "auth/mfa/verify", api + "auth/token", api + "me":
		budget, attempts = signInBudget, 8
	}
	ctx, stop := context.WithTimeout(parent, budget)
	defer stop()
	for attempt := 0; ; attempt++ {
		var acquiring, conn, handshake atomic.Bool
		trace := &httptrace.ClientTrace{
			GetConn:           func(string) { acquiring.Store(true) },
			TLSHandshakeStart: func() { handshake.Store(true) },
			GotConn:           func(httptrace.GotConnInfo) { conn.Store(true) },
		}
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, c.Origin+path, reader)
		if err != nil {
			return nil, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if strings.HasPrefix(path, "/mm/") {
			req.Header.Set("X-Requested-With", "XMLHttpRequest")
		}
		if strings.HasPrefix(path, filesAPI+"/content?") && method == "PUT" {
			if file != nil {
				req.Header.Set("If-Match", file.match)
			} else {
				req.Header.Set("If-None-Match", "*")
			}
			req.Header.Set("Content-Type", "application/octet-stream")
		} else if path == api+"me/avatar" && method == "PUT" {
			req.Header.Set("Content-Type", "application/octet-stream")
		} else if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("User-Agent", "TaygaDesktop/"+appVersion)
		res, err := c.http.Do(req)
		if err == nil {
			defer res.Body.Close()
			if res.StatusCode < 200 || res.StatusCode >= 300 {
				_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
				return nil, statusError(res.StatusCode)
			}
			limit := int64(maxRecord)
			if strings.HasPrefix(path, api+"me/avatar") || strings.HasPrefix(path, mm+"users/") && strings.HasSuffix(path, "/image") {
				limit = 2 << 20
			}
			raw, readErr := io.ReadAll(io.LimitReader(res.Body, limit+1))
			if int64(len(raw)) > limit && limit < maxRecord {
				return nil, errors.New("Фото больше 2 МиБ")
			}
			if len(raw) > maxRecord {
				return nil, errors.New("Ответ больше 32 МиБ")
			}
			if readErr != nil {
				return nil, connectionFailure(readErr, false)
			}
			if file != nil {
				file.tag = res.Header.Get("ETag")
			}
			return raw, nil
		}
		// GetConn precedes DNS, TCP and TLS. GotConn precedes any HTTP write.
		// For non-GETs require positive evidence that no connection was ever
		// handed to this request. A missing trace is not enough to replay it.
		beforeSend := acquiring.Load() && !conn.Load()
		tlsFailed := beforeSend && handshake.Load()
		if ctx.Err() != nil {
			return nil, connectionFailure(ctx.Err(), tlsFailed)
		}
		var netErr net.Error
		transient := disconnected(err) || errors.As(err, &netErr) && netErr.Timeout()
		if attempt+1 >= attempts || !transient || (!beforeSend && method != http.MethodGet) {
			return nil, connectionFailure(err, tlsFailed)
		}
		if c.onRetry != nil {
			c.onRetry(attempt + 2)
		}
		delay := (250 * time.Millisecond) << min(attempt, 4)
		select {
		case <-ctx.Done():
			return nil, connectionFailure(ctx.Err(), tlsFailed)
		case <-time.After(delay):
		}
	}
}

// The profile endpoint of a reachable Tayga server returns 401 when no
// credentials are provided. This check is independent from login and MFA.
func probeServer(ctx context.Context, origin string) error {
	base, err := normalize(origin)
	if err != nil {
		return err
	}
	c := newClient(ctx, nil, account{Origin: base})
	_, err = c.request("GET", api+"me", nil, "")
	if err == statusError(401) {
		return nil
	}
	if err == nil || err == statusError(404) {
		return errors.New("Сервер ответил, но API Тайги не найден. Проверьте адрес.")
	}
	return err
}
