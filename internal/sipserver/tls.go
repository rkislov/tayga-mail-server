package sipserver

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
)

type SIPCertificates interface {
	SIPServerCertificate(host string) (*tls.Certificate, error)
}

func (s *Server) startTLS(server *sipgo.Server, cfg config.SIPTLSConfig, certificates SIPCertificates, dtlsAddr string) error {
	var fallback *tls.Certificate
	var managed *tls.Certificate
	if certificates != nil {
		var err error
		managed, err = certificates.SIPServerCertificate(cfg.Host)
		if err != nil {
			return err
		}
	}
	if managed == nil && (cfg.CertFile != "" || cfg.KeyFile != "" || certificates == nil) {
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return fmt.Errorf("SIP TLS certificate: %w", err)
		}
		if err := cert.Leaf.VerifyHostname(cfg.Host); err != nil {
			return fmt.Errorf("SIP TLS host: %w", err)
		}
		fallback = &cert
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		if certificates != nil {
			cert, err := certificates.SIPServerCertificate(cfg.Host)
			if err != nil || cert != nil {
				return cert, err
			}
		}
		if fallback != nil {
			return fallback, nil
		}
		return nil, errors.New("no SIP certificate has been issued")
	}}
	s.tlsExpiry = func() *time.Time {
		cert, err := tlsConfig.GetCertificate(nil)
		if err != nil || cert == nil || cert.Leaf == nil {
			return nil
		}
		return &cert.Leaf.NotAfter
	}
	raw, err := net.Listen("tcp4", cfg.Listen)
	if err != nil {
		return err
	}
	listener := tls.NewListener(&admittedListener{Listener: raw, gate: s.admission, slots: make(chan struct{}, 2048)}, tlsConfig)
	address := listener.Addr().(*net.TCPAddr)
	client, err := sipgo.NewClient(s.ua, sipgo.WithClientAddr(net.JoinHostPort(cfg.Host, fmt.Sprint(address.Port))), sipgo.WithClientNAT(), sipgo.WithClientLogger(s.log))
	if err != nil {
		listener.Close()
		return err
	}
	uri := sip.Uri{User: "tayga", Host: cfg.Host, Port: address.Port, UriParams: sip.NewParams()}
	uri.UriParams.Add("transport", "tls")
	s.secureDialogs = sipgo.DialogUA{Client: client, RewriteContact: true, ContactHDR: sip.ContactHeader{Address: uri}}
	s.tlsConn, s.tlsDone, s.tlsPort, s.tlsHost, s.requireTLS = listener, make(chan struct{}), address.Port, cfg.Host, cfg.RequirePhones
	go func() {
		defer close(s.tlsDone)
		if err := server.ServeTLS(listener); err != nil && !errors.Is(err, net.ErrClosed) {
			s.log.Error("SIP TLS listener stopped", "error", err)
		}
	}()
	s.log.Info("SIP TLS listener enabled", "tcp", listener.Addr())
	if dtlsAddr != "" {
		return s.startDTLS(dtlsAddr, tlsConfig)
	}
	return nil
}

func (s *Server) phoneDialogs(transport string) *sipgo.DialogUA {
	if transport == "DTLS" {
		return &s.dtlsDialogs
	}
	if transport == "TCP" {
		return &s.tcpDialogs
	}
	if transport == "TLS" {
		return &s.secureDialogs
	}
	return &s.dialogs
}

func flowURI(user, source, transport string) (sip.Uri, error) {
	uri, err := sourceURI(user, source)
	if err == nil && (transport == "TLS" || transport == "TCP" || transport == "DTLS") {
		uri.UriParams = sip.NewParams()
		uri.UriParams.Add("transport", strings.ToLower(transport))
	}
	return uri, err
}
