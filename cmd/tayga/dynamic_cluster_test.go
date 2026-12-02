package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	netsmtp "net/smtp"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend/memory"
	imapclient "github.com/emersion/go-imap/client"
	imapserver "github.com/emersion/go-imap/server"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailcluster"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/davsource"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"golang.org/x/net/websocket"
)

var testPortBlock atomic.Uint32

func freePorts(t *testing.T, count int) int {
	t.Helper()
	for attempt := 0; attempt < 50; attempt++ {
		address := "127.0.0.1:0"
		if count > 1 {
			address = fmt.Sprintf("127.0.0.1:%d", 10000+(testPortBlock.Add(1)%500)*32)
		}
		first, err := net.Listen("tcp", address)
		if err != nil {
			continue
		}
		base := first.Addr().(*net.TCPAddr).Port
		listeners := []net.Listener{first}
		for i := 1; i < count && base+count < 65535; i++ {
			ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(base+i)))
			if err != nil {
				break
			}
			listeners = append(listeners, ln)
		}
		for _, ln := range listeners {
			ln.Close()
		}
		if len(listeners) == count {
			return base
		}
	}
	t.Fatal("cannot reserve test ports")
	return 0
}

func testClusterCertificates(t *testing.T) func(string) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "cluster runtime test CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(dir, "ca.pem")
	if err = os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	serial := int64(2)
	return func(name string) (string, string, string) {
		t.Helper()
		serial++
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &k.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		certFile, keyFile := filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
		if err = os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600); err != nil {
			t.Fatal(err)
		}
		return certFile, keyFile, caFile
	}
}

func TestDynamicRuntimeMattermostAndNativeProxy(t *testing.T) {
	exerciseDynamicRuntime(t, false)
}

func TestDynamicRuntimeDistributedMailboxes(t *testing.T) {
	exerciseDynamicRuntime(t, true)
}

func exerciseDynamicRuntime(t *testing.T, sharding bool) {
	store, dsn := postgresfixture.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	directory := &cluster.Directory{DB: store.DB()}
	if err := directory.Init(ctx); err != nil {
		t.Fatal(err)
	}
	issue := testClusterCertificates(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".cluster-volume-id"), []byte("runtime-test-volume\n"), 0600); err != nil {
		t.Fatal(err)
	}
	webappDir := filepath.Join(root, "webapp")
	if err := os.MkdirAll(webappDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webappDir, "root.html"), []byte("<html>runtime-webapp-v1311</html>"), 0600); err != nil {
		t.Fatal(err)
	}
	makeConfig := func(role, id string) *config.Config {
		c := config.Default()
		c.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
		c.Mailstore.Root = filepath.Join(root, "mail")
		c.Log.File = filepath.Join(root, id+".log")
		c.Server.Hostname = "mail.example.test"
		c.Server.SecretsKey = "integration-shared-signing-key"
		c.HTTP.PublicURL = "https://mail.example.test"
		c.HTTP.Listen = ""
		c.HTTP.TLSListen = ""
		c.Mattermost.Enabled = true
		c.Mattermost.WebAppDir = webappDir
		c.SMTP.MX = ""
		c.SMTP.Submission = ""
		c.SMTP.SMTPS = ""
		c.IMAP.Listen = "127.0.0.1:143"
		c.IMAP.IMAPS = ""
		c.POP3.Listen = ""
		c.POP3.POP3S = ""
		c.ManageSieve.Listen = ""
		cert, key, ca := issue(id)
		c.Cluster = config.ClusterConfig{Role: role, NodeID: id, Capacity: 1, CertFile: cert, KeyFile: key, CAFile: ca, Frontends: []string{"frontend"}, BasePort: freePorts(t, 20), VolumeID: "runtime-test-volume", MailSharding: sharding, MailPeers: []string{"backend-a", "backend-b"}}
		if role == "backend" {
			c.Cluster.Listen = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
			c.Cluster.Endpoint = "https://" + c.Cluster.Listen
		}
		c.TLS.CertFile = cert
		c.TLS.KeyFile = key
		c.TLS.AutoGenerate = false
		c.TLS.CertsDir = filepath.Join(root, id+"-certs")
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		return c
	}
	type running struct {
		done chan struct{}
		stop context.CancelFunc
		err  error
	}
	var runs []*running
	start := func(c *config.Config) *running {
		nodeCtx, stop := context.WithCancel(ctx)
		run := &running{done: make(chan struct{}), stop: stop}
		runs = append(runs, run)
		go func() { run.err = runDynamicCluster(nodeCtx, c); close(run.done) }()
		return run
	}
	defer func() {
		cancel()
		for _, run := range runs {
			select {
			case <-run.done:
				if run.err != nil {
					t.Error(run.err)
				}
			case <-time.After(10 * time.Second):
				t.Error("runtime did not stop")
			}
		}
	}()
	a := makeConfig("backend", "backend-a")
	runA := start(a)
	wait := func(check func() bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatal("cluster startup timed out")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	wait(func() bool {
		nodes, err := directory.Nodes(ctx)
		return err == nil && len(nodes) == 1 && nodes[0].State == "ready"
	})
	workspace, err := directory.Resolve(ctx, workspaceKey)
	if err != nil || workspace.NodeID != "backend-a" {
		t.Fatalf("workspace owner: %+v %v", workspace, err)
	}
	b := makeConfig("backend", "backend-b")
	runB := start(b)
	wait(func() bool {
		nodes, err := directory.Nodes(ctx)
		return err == nil && len(nodes) == 2 && nodes[0].State == "ready" && nodes[1].State == "ready"
	})
	front := makeConfig("frontend", "frontend")
	front.HTTP.Listen = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
	front.IMAP.Listen = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
	if sharding {
		front.SMTP.MX = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
		front.SMTP.Submission = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
		front.SMTP.SMTPS = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
		front.ManageSieve.Listen = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
		front.POP3.Listen = fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
	}
	front.Mailstore.Root = filepath.Join(root, "frontend-unmounted", "maildir")
	start(front)
	base := "http://" + front.HTTP.Listen
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	wait(func() bool {
		response, err := client.Get(base + "/api/v4/system/ping")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		return response.StatusCode == 200
	})
	// Monitoring is served by the frontend itself and counts both roles.
	wait(func() bool {
		response, err := client.Get(base + "/metrics")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode == 200 && strings.Contains(string(body), `tayga_deployment_info{mode="cluster"} 1`) && strings.Contains(string(body), `node="frontend",role="frontend"`) && strings.Contains(string(body), `node="backend-a",role="backend"`) && strings.Contains(string(body), `node="backend-b",role="backend"`)
	})
	// Private backend metrics accept pinned mTLS peers and need no user route.
	_, monitorTLS, err := cluster.LoadTLS(front.Cluster.CertFile, front.Cluster.KeyFile, front.Cluster.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	monitorClient := mailcluster.NewClient(monitorTLS)
	defer monitorClient.CloseIdleConnections()
	metricResponse, err := monitorClient.Get(a.Cluster.Endpoint + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	metricResponse.Body.Close()
	if metricResponse.StatusCode != 200 {
		t.Fatal("pinned monitoring peer denied", metricResponse.StatusCode)
	}
	outsiderCert, outsiderKey, outsiderCA := issue("untrusted-monitor")
	_, outsiderTLS, err := cluster.LoadTLS(outsiderCert, outsiderKey, outsiderCA)
	if err != nil {
		t.Fatal(err)
	}
	outsiderClient := mailcluster.NewClient(outsiderTLS)
	defer outsiderClient.CloseIdleConnections()
	metricResponse, err = outsiderClient.Get(a.Cluster.Endpoint + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	metricResponse.Body.Close()
	if metricResponse.StatusCode != 403 {
		t.Fatal("unpinned monitoring peer accepted", metricResponse.StatusCode)
	}
	tenant, err := store.CreateTenant(ctx, "runtime")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, "runtime.test")
	if err != nil {
		t.Fatal(err)
	}
	layer := auth.NewLayer(store, front.LDAP, front.MFA, front.OIDC)
	var tokens []string
	var owners []string
	var mailUsers []*storage.User
	hasher := auth.Argon2id{Memory: 1024, Time: 1, Threads: 1}
	passwordHash, err := hasher.Hash("mailbox-test-password")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob"} {
		user, err := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@runtime.test", LocalPart: name, Enabled: true, AuthSource: "local", PasswordHash: passwordHash})
		if err != nil {
			t.Fatal(err)
		}
		pair, err := layer.Tokens.IssueTokens(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, pair.AccessToken)
		mailUsers = append(mailUsers, user)
		req, _ := http.NewRequest("GET", base+"/api/v4/users/me", nil)
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("Mattermost status: %d", response.StatusCode)
		}
		route, err := directory.Resolve(ctx, "mattermost:"+user.ID)
		if err != nil {
			t.Fatal(err)
		}
		owners = append(owners, route.NodeID)
	}
	if owners[0] == owners[1] {
		t.Fatalf("accounts not distributed across active backends: %v", owners)
	}

	// The official webapp retains cookie authentication through the cluster gateway.
	req, _ := http.NewRequest("GET", base+"/mattermost/api/v4/users/me", nil)
	req.AddCookie(&http.Cookie{Name: "MMAUTHTOKEN", Value: tokens[0]})
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || !bytes.Contains(data, []byte(mailUsers[0].Email)) {
		t.Fatalf("webapp cookie routing: %d %s", response.StatusCode, data)
	}
	response, err = client.Get(base + "/mattermost/")
	if err != nil {
		t.Fatal(err)
	}
	data, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || !bytes.Contains(data, []byte("runtime-webapp-v1311")) {
		t.Fatalf("standard webapp lost: %d %s", response.StatusCode, data)
	}
	if sharding {
		var mailOwners []string
		for i, user := range mailUsers {
			req, _ := http.NewRequest("GET", base+"/api/v1/mail/mailboxes", nil)
			req.Header.Set("Authorization", "Bearer "+tokens[i])
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != 200 {
				body, _ := io.ReadAll(response.Body)
				response.Body.Close()
				t.Fatalf("mail API: %d %s", response.StatusCode, body)
			}
			response.Body.Close()
			route, err := directory.Resolve(ctx, mailcluster.Account(user.ID))
			if err != nil {
				t.Fatal(err)
			}
			mailOwners = append(mailOwners, route.NodeID)
		}
		if mailOwners[0] == mailOwners[1] {
			t.Fatalf("mailboxes not distributed: %v", mailOwners)
		}
		if mailOwners[0] != "backend-a" {
			mailUsers[0], mailUsers[1] = mailUsers[1], mailUsers[0]
			tokens[0], tokens[1] = tokens[1], tokens[0]
		}
		sender, err := netsmtp.Dial(front.SMTP.MX)
		if err != nil {
			t.Fatal(err)
		}
		if err = sender.Hello("sender.example.test"); err != nil {
			t.Fatal(err)
		}
		if err = sender.Mail("outside@example.test"); err != nil {
			t.Fatal(err)
		}
		for _, user := range mailUsers {
			if err = sender.Rcpt(user.Email); err != nil {
				t.Fatal(err)
			}
		}
		body, err := sender.Data()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = body.Write([]byte("From: outside@example.test\r\nTo: alice@runtime.test, bob@runtime.test\r\nSubject: Distributed delivery\r\nMessage-ID: <cluster-test@example.test>\r\n\r\nMailbox owner payload\r\n")); err != nil {
			t.Fatal(err)
		}
		if err = body.Close(); err != nil {
			t.Fatal(err)
		}
		sender.Quit()
		caPEM, err := os.ReadFile(front.Cluster.CAFile)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(caPEM)
		for _, user := range mailUsers {
			mailbox, err := store.GetMailbox(ctx, user.ID, "INBOX")
			if err != nil {
				t.Fatal(err)
			}
			messages, err := store.ListMessages(ctx, mailbox.ID)
			if err != nil || len(messages) != 1 {
				t.Fatalf("mail delivery for %s: %d %v", user.Email, len(messages), err)
			}
			connection, err := imapclient.Dial(front.IMAP.Listen)
			if err != nil {
				t.Fatal(err)
			}
			if err = connection.StartTLS(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: "127.0.0.1"}); err != nil {
				t.Fatal(err)
			}
			if err = connection.Login(user.Email, "mailbox-test-password"); err != nil {
				t.Fatal(err)
			}
			selected, err := connection.Select("INBOX", false)
			if err != nil || selected.Messages != 1 {
				t.Fatalf("owner IMAP SELECT: %+v %v", selected, err)
			}
			set := new(imap.SeqSet)
			set.AddNum(1)
			events := make(chan *imap.Message, 1)
			if err = connection.Fetch(set, []imap.FetchItem{imap.FetchUid, imap.FetchRFC822Size}, events); err != nil {
				t.Fatal(err)
			}
			if event := <-events; event == nil || event.Uid == 0 || event.Size == 0 {
				t.Fatalf("IMAP FETCH failed: %+v", event)
			}
			connection.Logout()
			pop, err := net.DialTimeout("tcp", front.POP3.Listen, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			pop.SetDeadline(time.Now().Add(10 * time.Second))
			popReader := bufio.NewReader(pop)
			checkPOP := func() string {
				t.Helper()
				line, err := popReader.ReadString('\n')
				if err != nil || !strings.HasPrefix(line, "+OK") {
					t.Fatalf("POP3 response: %q %v", line, err)
				}
				return line
			}
			checkPOP()
			fmt.Fprint(pop, "STLS\r\n")
			checkPOP()
			secured := tls.Client(pop, &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: "127.0.0.1"})
			if err = secured.Handshake(); err != nil {
				t.Fatal(err)
			}
			pop = secured
			popReader = bufio.NewReader(pop)
			fmt.Fprintf(pop, "USER %s\r\n", user.Email)
			checkPOP()
			fmt.Fprint(pop, "PASS mailbox-test-password\r\n")
			checkPOP()
			fmt.Fprint(pop, "STAT\r\n")
			if line := checkPOP(); !strings.HasPrefix(line, "+OK 1 ") {
				t.Fatalf("owner POP3 STAT: %q", line)
			}
			fmt.Fprint(pop, "QUIT\r\n")
			checkPOP()
			pop.Close()
		}
	}
	for _, token := range tokens {
		for _, mode := range []string{"challenge", "bearer", "cookie"} {
			config, err := websocket.NewConfig("ws://"+front.HTTP.Listen+"/api/v4/websocket", base)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "bearer" {
				config.Header.Set("Authorization", "Bearer "+token)
			}
			if mode == "cookie" {
				config.Header.Set("Cookie", "MMAUTHTOKEN="+token)
			}
			ws, err := websocket.DialConfig(config)
			if err != nil {
				t.Fatal(err)
			}
			ws.SetReadDeadline(time.Now().Add(5 * time.Second))
			if mode == "challenge" {
				if err = websocket.JSON.Send(ws, map[string]any{"seq": 1, "action": "authentication_challenge", "data": map[string]string{"token": token}}); err != nil {
					t.Fatal(err)
				}
				var ack map[string]any
				if err = websocket.JSON.Receive(ws, &ack); err != nil || ack["status"] != "OK" {
					t.Fatalf("routed %s auth: %v %v", mode, ack, err)
				}
			}
			var hello map[string]any
			if err = websocket.JSON.Receive(ws, &hello); err != nil || hello["event"] != "hello" {
				t.Fatalf("routed %s hello: %v %v", mode, hello, err)
			}
			// This exceeds a default 4KiB client write buffer. The proxy must send
			// one complete frame to the backend's x/net JSON decoder.
			if err = websocket.JSON.Send(ws, map[string]any{"seq": 3, "action": "ping", "padding": strings.Repeat("x", 60000)}); err != nil {
				t.Fatal(err)
			}
			var pong map[string]any
			if err = websocket.JSON.Receive(ws, &pong); err != nil || pong["seq_reply"] != float64(3) || pong["status"] != "OK" {
				t.Fatalf("routed %s large ping: %v %v", mode, pong, err)
			}
			ws.Close()
		}
	}

	// Existing mail protocols are proxied through the same mTLS owner guard.
	conn, err := net.DialTimeout("tcp", front.IMAP.Listen, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	greeting, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(greeting, "* OK") {
		t.Fatalf("native IMAP greeting: %q", greeting)
	}
	if _, err = os.Stat(front.Mailstore.Root); !os.IsNotExist(err) {
		t.Fatalf("frontend touched Maildir: %v", err)
	}
	// The non-owner must never start a second copy of workspace listeners.
	if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", b.Cluster.BasePort), 100*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("second workspace writer group started")
	}
	if sharding {
		old, err := directory.Resolve(ctx, mailcluster.Account(mailUsers[0].ID))
		if err != nil {
			t.Fatal(err)
		}
		if old.NodeID != "backend-a" {
			t.Fatalf("unexpected initial owner: %+v", old)
		}
		// Persist an inactive user's in-flight job without connecting that
		// user again. Recovery must reassign the key and resume its queue.
		inactive, e := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "inactive@runtime.test", LocalPart: "inactive", Enabled: true, AuthSource: "local", PasswordHash: passwordHash})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = store.DB().Exec(`INSERT INTO dynamic_cluster_accounts(account_id,node_id,incarnation,generation) VALUES($1,$2,$3,1)`, mailcluster.Account(inactive.ID), old.NodeID, old.Incarnation); e != nil {
			t.Fatal(e)
		}
		inactiveJob := storage.NewID()
		if _, e = store.DB().Exec(`INSERT INTO calendar_deliveries(id,sender,recipient,recipient_user_id,subject,data,next_attempt,created_at,lease_token,lease_until) VALUES($1,$2,$3,$4,'Inactive recovery',$5,0,0,'abandoned-attempt',floor(extract(epoch FROM clock_timestamp())*1000)::bigint+600000)`, inactiveJob, mailUsers[1].Email, inactive.Email, inactive.ID, []byte("Subject: Inactive recovery\r\n\r\ncommitted before failure")); e != nil {
			t.Fatal(e)
		}
		runA.stop()
		select {
		case <-runA.done:
		case <-time.After(10 * time.Second):
			t.Fatal("old backend did not stop")
		}
		// Simulate heartbeat expiry, without fencing or transferring workspace.
		if _, err = store.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1`, old.NodeID); err != nil {
			t.Fatal(err)
		}
		if _, err = directory.Resolve(ctx, workspaceKey); !errors.Is(err, cluster.ErrUnavailable) {
			t.Fatalf("workspace transferred without fencing: %v", err)
		}
		requestAPI := func(method, path, body string, headers map[string]string) (int, []byte) {
			t.Helper()
			request, _ := http.NewRequest(method, base+path, strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+tokens[1])
			for key, value := range headers {
				request.Header.Set(key, value)
			}
			response, e := client.Do(request)
			if e != nil {
				t.Fatal(e)
			}
			data, e := io.ReadAll(response.Body)
			response.Body.Close()
			if e != nil {
				t.Fatal(e)
			}
			return response.StatusCode, data
		}
		for _, path := range []string{"/", "/index.html"} {
			if code, body := requestAPI("GET", path, "", nil); code != 200 || !strings.Contains(string(body), "<html") {
				t.Fatalf("frontend shell without workspace: %d %s", code, body)
			}
		}
		if code, body := requestAPI("GET", "/readyz", "", nil); code != 200 {
			t.Fatalf("frontend readiness without workspace: %d %s", code, body)
		}
		loginBody, _ := json.Marshal(map[string]string{"email": mailUsers[1].Email, "password": "mailbox-test-password"})
		code, body := requestAPI("POST", "/api/v1/auth/login", string(loginBody), map[string]string{"Content-Type": "application/json"})
		if code != 200 {
			t.Fatalf("login without workspace: %d %s", code, body)
		}
		var login auth.LoginResult
		if err := json.Unmarshal(body, &login); err != nil || login.Tokens == nil {
			t.Fatalf("login response: %s %v", body, err)
		}
		refreshBody, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": login.Tokens.RefreshToken})
		if code, body := requestAPI("POST", "/api/v1/auth/token", string(refreshBody), nil); code != 200 {
			t.Fatalf("refresh without workspace: %d %s", code, body)
		}
		if code, _ := requestAPI("POST", "/api/v1/auth/token", string(refreshBody), nil); code != 401 {
			t.Fatalf("replayed refresh accepted: %d", code)
		}
		var authAssignments int
		if err := store.DB().QueryRow(`SELECT count(*) FROM dynamic_cluster_accounts WHERE account_id=$1`, cluster.AuthIngressAccount).Scan(&authAssignments); err != nil || authAssignments != 0 {
			t.Fatalf("auth created persistent assignment: %d %v", authAssignments, err)
		}
		if e := store.PutSetting(ctx, "domain.gal."+domain.ID, "true"); e != nil {
			t.Fatal(e)
		}
		for _, path := range []string{"/api/v1/me", "/api/v1/calendar/calendars", "/api/v1/contacts/books", "/api/v1/notes", "/api/v1/tasks", "/api/v1/directory", "/api/v1/notifications", "/api/v1/push", "/api/v1/sieve/scripts", "/api/v1/travel/preferences"} {
			if code, body := requestAPI("GET", path, "", nil); code != 200 {
				t.Fatalf("distributed collaboration %s: %d %s", path, code, body)
			}
		}

		openNotices := func(last string) (*http.Response, *bufio.Reader) {
			request, _ := http.NewRequest("GET", base+"/api/v1/notifications/stream?access_token="+tokens[1], nil)
			if last != "" {
				request.Header.Set("Last-Event-ID", last)
			}
			streamClient := &http.Client{Timeout: 10 * time.Second}
			response, err := streamClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != 200 {
				data, _ := io.ReadAll(response.Body)
				response.Body.Close()
				t.Fatalf("SSE without workspace: %d %s", response.StatusCode, data)
			}
			return response, bufio.NewReader(response.Body)
		}
		readNotice := func(reader *bufio.Reader, wanted string) string {
			t.Helper()
			id := ""
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(line, "id: ") {
					id = strings.TrimSpace(strings.TrimPrefix(line, "id: "))
				}
				if strings.HasPrefix(line, "data: ") {
					var event notify.Event
					if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data: "))), &event) == nil && event.ID == wanted {
						return id
					}
				}
			}
		}
		stream, reader := openNotices("")
		// Read ready before publishing so the initial baseline cannot hide this event.
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(line) == "" {
				break
			}
		}
		journal := &notify.Journal{Store: store}
		if err := journal.Publish(ctx, mailUsers[1].ID, notify.Event{ID: "runtime-live-notice", Kind: notify.KindSystem, Title: "Cross-backend event"}); err != nil {
			t.Fatal(err)
		}
		notificationCursor := readNotice(reader, "runtime-live-notice")
		stream.Body.Close()
		if code, body := requestAPI("GET", "/api/v1/notifications", "", nil); code != 200 || !bytes.Contains(body, []byte("runtime-live-notice")) {
			t.Fatalf("durable notification history: %d %s", code, body)
		}
		for _, path := range []string{"/dav/cal/", "/dav/card/"} {
			if code, body := requestAPI("PROPFIND", path, `<d:propfind xmlns:d="DAV:"><d:allprop/></d:propfind>`, map[string]string{"Depth": "0", "Content-Type": "application/xml"}); code != 207 {
				t.Fatalf("native collaboration DAV %s: %d %s", path, code, body)
			}
		}
		caPEM, err := os.ReadFile(front.Cluster.CAFile)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(caPEM)
		publicTLS := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: "127.0.0.1"}
		for _, address := range []string{front.SMTP.MX, front.SMTP.Submission, front.SMTP.SMTPS} {
			var sender *netsmtp.Client
			if address == front.SMTP.SMTPS {
				conn, e := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", address, publicTLS.Clone())
				if e != nil {
					t.Fatal(e)
				}
				conn.SetDeadline(time.Now().Add(10 * time.Second))
				sender, err = netsmtp.NewClient(conn, "127.0.0.1")
			} else {
				sender, err = netsmtp.Dial(address)
			}
			if err != nil {
				t.Fatal(err)
			}
			if address != front.SMTP.SMTPS {
				if err = sender.StartTLS(publicTLS.Clone()); err != nil {
					t.Fatal(err)
				}
			}
			if address != front.SMTP.MX {
				if err = sender.Auth(netsmtp.PlainAuth("", mailUsers[1].Email, "mailbox-test-password", "127.0.0.1")); err != nil {
					t.Fatal(err)
				}
			}
			if err = sender.Mail(mailUsers[1].Email); err != nil {
				t.Fatal(err)
			}
			if err = sender.Rcpt(mailUsers[1].Email); err != nil {
				t.Fatal(err)
			}
			body, e := sender.Data()
			if e != nil {
				t.Fatal(e)
			}
			if _, e = fmt.Fprintf(body, "From: %s\r\nTo: %s\r\nSubject: Healthy ingress without workspace\r\n\r\nDelivered before fencing\r\n", mailUsers[1].Email, mailUsers[1].Email); e != nil {
				t.Fatal(e)
			}
			if err = body.Close(); err != nil {
				t.Fatal(err)
			}
			sender.Quit()
		}
		scripts, err := net.DialTimeout("tcp", front.ManageSieve.Listen, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		scripts.SetDeadline(time.Now().Add(10 * time.Second))
		scriptReader := bufio.NewReader(scripts)
		readSieve := func() {
			t.Helper()
			for i := 0; i < 20; i++ {
				line, e := scriptReader.ReadString('\n')
				if e != nil {
					t.Fatal(e)
				}
				if strings.HasPrefix(line, "OK") {
					return
				}
				if strings.HasPrefix(line, "NO") {
					t.Fatalf("ManageSieve rejected command: %s", line)
				}
			}
			t.Fatal("ManageSieve response did not terminate")
		}
		readSieve()
		fmt.Fprint(scripts, "STARTTLS\r\n")
		readSieve()
		secured := tls.Client(scripts, publicTLS.Clone())
		if err = secured.Handshake(); err != nil {
			t.Fatal(err)
		}
		scripts = secured
		scriptReader = bufio.NewReader(scripts)
		readSieve()
		fmt.Fprintf(scripts, "AUTHENTICATE \"PLAIN\" \"%s\"\r\n", base64.StdEncoding.EncodeToString([]byte("\x00"+mailUsers[1].Email+"\x00mailbox-test-password")))
		readSieve()
		fmt.Fprint(scripts, "LISTSCRIPTS\r\n")
		readSieve()
		fmt.Fprint(scripts, "LOGOUT\r\n")
		readSieve()
		scripts.Close()
		// External-account management is served by the mailbox owner too.
		// Keep the source disabled: this test does not contact external hosts.
		sourceBody := []byte(`{"name":"External","protocol":"pop3","host":"external.invalid","port":995,"security":"tls","username":"external-user","password":"private-source-password","target_folder":"Imported","interval_minutes":15,"enabled":false}`)
		sourceRequest, _ := http.NewRequest("POST", base+"/api/v1/mail-sources", bytes.NewReader(sourceBody))
		sourceRequest.Header.Set("Authorization", "Bearer "+tokens[1])
		sourceResponse, e := client.Do(sourceRequest)
		if e != nil {
			t.Fatal(e)
		}
		savedBody, e := io.ReadAll(sourceResponse.Body)
		sourceResponse.Body.Close()
		if e != nil || sourceResponse.StatusCode != 200 || bytes.Contains(savedBody, []byte("private-source-password")) {
			t.Fatalf("source API unavailable or leaked credentials: status=%d err=%v", sourceResponse.StatusCode, e)
		}
		sourceRequest, _ = http.NewRequest("GET", base+"/api/v1/mail-sources", nil)
		sourceRequest.Header.Set("Authorization", "Bearer "+tokens[1])
		sourceResponse, e = client.Do(sourceRequest)
		if e != nil {
			t.Fatal(e)
		}
		listedBody, e := io.ReadAll(sourceResponse.Body)
		sourceResponse.Body.Close()
		if e != nil || sourceResponse.StatusCode != 200 || !bytes.Contains(listedBody, []byte("external.invalid")) {
			t.Fatalf("source list unavailable without workspace: status=%d err=%v", sourceResponse.StatusCode, e)
		}
		if _, e = directory.Resolve(ctx, workspaceKey); !errors.Is(e, cluster.ErrUnavailable) {
			t.Fatalf("source API unexpectedly transferred workspace: %v", e)
		}
		// Enable learning after startup. Backend settings refresh must activate
		// both the worker and the policy used by mail HTTP mutations.
		type learningRequest struct{ user, path string }
		learned := make(chan learningRequest, 8)
		controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			learned <- learningRequest{r.Header.Get("User"), r.URL.Path}
			io.WriteString(w, `{"success":true}`)
		}))
		defer controller.Close()
		spamSettings, _ := json.Marshal(map[string]any{"enabled": true, "backend": "rspamd", "learning": map[string]any{"url": controller.URL}})
		if err = store.PutSetting(ctx, "spam", string(spamSettings)); err != nil {
			t.Fatal(err)
		}
		inbox, e := store.GetMailbox(ctx, mailUsers[1].ID, "INBOX")
		if e != nil {
			t.Fatal(e)
		}
		learningMessages, e := store.ListMessages(ctx, inbox.ID)
		if e != nil || len(learningMessages) < 2 {
			t.Fatal("learning messages missing")
		}
		if _, err = store.DB().Exec(`INSERT INTO spam_learning_jobs(message_id,user_id,domain_id,class,next_attempt,updated_at) VALUES($1,$2,$3,'spam',0,0)`, learningMessages[0].ID, mailUsers[1].ID, mailUsers[1].DomainID); err != nil {
			t.Fatal(err)
		}
		expectLearning := func(path string) {
			t.Helper()
			select {
			case got := <-learned:
				if got.user != mailUsers[1].Email || got.path != path {
					t.Fatalf("unexpected training: %+v", got)
				}
			case <-time.After(12 * time.Second):
				t.Fatal("learning stalled without workspace")
			}
		}
		expectLearning("/learnspam")
		junk, e := store.GetMailbox(ctx, mailUsers[1].ID, "Junk")
		if e != nil {
			t.Fatal(e)
		}
		moveForLearning := func(destination string) {
			t.Helper()
			payload, _ := json.Marshal(map[string]string{"mailbox_id": destination})
			request, _ := http.NewRequest("POST", base+"/api/v1/mail/messages/"+learningMessages[1].ID+"/move", bytes.NewReader(payload))
			request.Header.Set("Authorization", "Bearer "+tokens[1])
			response, e := client.Do(request)
			if e != nil {
				t.Fatal(e)
			}
			response.Body.Close()
			if response.StatusCode != 200 {
				t.Fatalf("learning move failed: %d", response.StatusCode)
			}
		}
		moveForLearning(junk.ID)
		expectLearning("/learnspam")
		moveForLearning(inbox.ID)
		expectLearning("/learnham")
		wait(func() bool {
			var done bool
			e := store.DB().QueryRow(`SELECT state='done' AND class='ham' FROM spam_learning_jobs WHERE message_id=$1`, learningMessages[1].ID).Scan(&done)
			return e == nil && done
		})
		if _, e = directory.Resolve(ctx, workspaceKey); !errors.Is(e, cluster.ErrUnavailable) {
			t.Fatalf("learning unexpectedly transferred workspace: %v", e)
		}
		// An IMAP job submitted through the frontend runs on the healthy
		// mailbox owner even while workspace cannot be reassigned.
		provider := memory.New()
		providerUser, _ := provider.Login(nil, "username", "password")
		if err = providerUser.CreateMailbox("Archive"); err != nil {
			t.Fatal(err)
		}
		providerBox, e := providerUser.GetMailbox("Archive")
		if e != nil {
			t.Fatal(e)
		}
		for i := range 2 {
			raw := fmt.Sprintf("From: source@example.net\r\nSubject: Cluster import %d\r\nMessage-ID: <runtime-import-%d@example.net>\r\n\r\nBody\r\n", i, i)
			if err = providerBox.CreateMessage([]string{imap.SeenFlag}, time.Now(), bytes.NewBufferString(raw)); err != nil {
				t.Fatal(err)
			}
		}
		providerServer := imapserver.New(provider)
		providerServer.AllowInsecureAuth = true
		providerListener, e := net.Listen("tcp", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		defer providerServer.Close()
		go providerServer.Serve(providerListener)
		providerHost, providerPortText, _ := net.SplitHostPort(providerListener.Addr().String())
		providerPort, _ := strconv.Atoi(providerPortText)
		if _, err = store.DB().Exec(`UPDATE users SET migration_enabled='on' WHERE id=$1`, mailUsers[1].ID); err != nil {
			t.Fatal(err)
		}
		importBody, _ := json.Marshal(map[string]any{"kind": "imap", "host": providerHost, "port": providerPort, "tls": false, "username": "username", "password": "password", "options": map[string]any{"folders": []string{"Archive"}}})
		importRequest, _ := http.NewRequest("POST", base+"/api/v1/migration/jobs", bytes.NewReader(importBody))
		importRequest.Header.Set("Authorization", "Bearer "+tokens[1])
		importResponse, e := client.Do(importRequest)
		if e != nil {
			t.Fatal(e)
		}
		var imported struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Copied int64  `json:"copied"`
			Errors int64  `json:"errors"`
		}
		if e = json.NewDecoder(importResponse.Body).Decode(&imported); e != nil {
			t.Fatal(e)
		}
		importResponse.Body.Close()
		if importResponse.StatusCode != 201 || imported.ID == "" {
			t.Fatalf("import API unavailable: %d", importResponse.StatusCode)
		}
		wait(func() bool {
			request, _ := http.NewRequest("GET", base+"/api/v1/migration/jobs/"+imported.ID, nil)
			request.Header.Set("Authorization", "Bearer "+tokens[1])
			response, e := client.Do(request)
			if e != nil {
				return false
			}
			defer response.Body.Close()
			return json.NewDecoder(response.Body).Decode(&imported) == nil && imported.Status == "done"
		})
		if imported.Copied != 2 || imported.Errors != 0 {
			t.Fatalf("distributed import result: %+v", imported)
		}
		archive, e := store.GetMailbox(ctx, mailUsers[1].ID, "Archive")
		if e != nil {
			t.Fatal(e)
		}
		archiveMessages, e := store.ListMessages(ctx, archive.ID)
		if e != nil || len(archiveMessages) != 2 {
			t.Fatalf("imported archive: %d %v", len(archiveMessages), e)
		}
		if _, e = directory.Resolve(ctx, workspaceKey); !errors.Is(e, cluster.ErrUnavailable) {
			t.Fatalf("import unexpectedly transferred workspace: %v", e)
		}
		for _, kind := range []string{"caldav", "carddav"} {
			davProvider := davsource.New(t, kind)
			defer davProvider.Close()
			url := davProvider.URL + "/"
			if kind == "caldav" {
				url = davProvider.URL + "/calendar/"
			}
			payload, _ := json.Marshal(map[string]any{"kind": kind, "url": url, "username": "source-user", "password": "source-secret"})
			request, _ := http.NewRequest("POST", base+"/api/v1/migration/jobs", bytes.NewReader(payload))
			request.Header.Set("Authorization", "Bearer "+tokens[1])
			response, e := client.Do(request)
			if e != nil {
				t.Fatal(e)
			}
			if e = json.NewDecoder(response.Body).Decode(&imported); e != nil {
				t.Fatal(e)
			}
			response.Body.Close()
			if response.StatusCode != 201 {
				t.Fatalf("%s import API: %d", kind, response.StatusCode)
			}
			wait(func() bool {
				request, _ := http.NewRequest("GET", base+"/api/v1/migration/jobs/"+imported.ID, nil)
				request.Header.Set("Authorization", "Bearer "+tokens[1])
				response, e := client.Do(request)
				if e != nil {
					return false
				}
				defer response.Body.Close()
				return json.NewDecoder(response.Body).Decode(&imported) == nil && imported.Status == "done"
			})
			if imported.Copied != 2 || imported.Errors != 0 {
				t.Fatalf("%s runtime import: %+v", kind, imported)
			}
			if kind == "caldav" {
				cal, e := store.GetCalendarByName(ctx, mailUsers[1].ID, "default")
				if e != nil {
					t.Fatal(e)
				}
				objects, e := store.ListCalendarObjects(ctx, cal.ID)
				if e != nil || len(objects) != 2 {
					t.Fatalf("calendar runtime objects: %d %v", len(objects), e)
				}
			} else {
				book, e := store.GetAddressBookByName(ctx, mailUsers[1].ID, "default")
				if e != nil {
					t.Fatal(e)
				}
				objects, e := store.ListAddressObjects(ctx, book.ID)
				if e != nil || len(objects) != 2 {
					t.Fatalf("contact runtime objects: %d %v", len(objects), e)
				}
			}
		}
		if _, e = directory.Resolve(ctx, workspaceKey); !errors.Is(e, cluster.ErrUnavailable) {
			t.Fatalf("DAV import unexpectedly transferred workspace: %v", e)
		}

		waitBackground := func(check func() bool) {
			t.Helper()
			deadline := time.Now().Add(35 * time.Second)
			for !check() {
				if time.Now().After(deadline) {
					t.Fatal("background queue did not progress without workspace")
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		// Both queues must make progress before workspace ownership can move.
		calendarRecipient, e := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "calendar-recipient@runtime.test", LocalPart: "calendar-recipient", Enabled: true, AuthSource: "local", PasswordHash: passwordHash})
		if e != nil {
			t.Fatal(e)
		}
		runtimeCalendar, e := store.GetCalendarByName(ctx, mailUsers[1].ID, "default")
		if e != nil {
			t.Fatal(e)
		}
		meeting, _ := json.Marshal(map[string]any{"uid": "distributed-delivery-runtime", "summary": "Background delivery without workspace", "start": "2027-10-19T10:00:00Z", "end": "2027-10-19T11:00:00Z", "attendees": []map[string]string{{"email": calendarRecipient.Email}}})
		if code, body := requestAPI("POST", "/api/v1/calendar/calendars/"+runtimeCalendar.ID+"/events", string(meeting), nil); code != 200 {
			t.Fatalf("queue scheduling mail: %d %s", code, body)
		}
		waitBackground(func() bool {
			var n int
			return store.DB().QueryRow(`SELECT count(*) FROM calendar_deliveries WHERE recipient_user_id=$1 AND state='done'`, calendarRecipient.ID).Scan(&n) == nil && n == 1
		})
		recipientInbox, e := store.GetMailbox(ctx, calendarRecipient.ID, "INBOX")
		if e != nil {
			t.Fatal(e)
		}
		recipientMessages, e := store.ListMessages(ctx, recipientInbox.ID)
		if e != nil || len(recipientMessages) != 1 {
			t.Fatalf("distributed calendar delivery: %d %v", len(recipientMessages), e)
		}
		if code, body := requestAPI("PUT", "/api/v1/travel/preferences", `{"mode":"auto"}`, nil); code != 200 {
			t.Fatalf("travel preference: %d %s", code, body)
		}
		ticketClient, e := imapclient.Dial(front.IMAP.Listen)
		if e != nil {
			t.Fatal(e)
		}
		if e = ticketClient.StartTLS(publicTLS); e != nil {
			ticketClient.Logout()
			t.Fatal(e)
		}
		if e = ticketClient.Login(mailUsers[1].Email, "mailbox-test-password"); e != nil {
			ticketClient.Logout()
			t.Fatal(e)
		}
		if e = ticketClient.Create("TravelCheck"); e != nil {
			ticketClient.Logout()
			t.Fatal(e)
		}
		ticket := []byte("From: travel@outside.test\r\nTo: " + mailUsers[1].Email + "\r\nSubject: Itinerary\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nFlight:SU1234\nFrom:Moscow\nTo:Delhi\nDeparture:2027-10-25 23:30 UTC+3\nArrival:2027-10-26 07:00 +05:30\nPassenger:TEST PERSON\nBooking:TEST123\nSeat:12A")
		if e = ticketClient.Append("TravelCheck", nil, time.Time{}, bytes.NewReader(ticket)); e != nil {
			ticketClient.Logout()
			t.Fatal(e)
		}
		ticketClient.Logout()
		waitBackground(func() bool {
			var n int
			return store.DB().QueryRow(`SELECT count(*) FROM travel_candidates WHERE user_id=$1 AND state='saved'`, mailUsers[1].ID).Scan(&n) == nil && n == 1
		})
		if _, e = directory.Resolve(ctx, workspaceKey); !errors.Is(e, cluster.ErrUnavailable) {
			t.Fatalf("background queues unexpectedly transferred workspace: %v", e)
		}
		if err = directory.Fence(ctx, old.NodeID, old.Incarnation, "software test: backend stopped; real VM fencing is tested separately"); err != nil {
			t.Fatal(err)
		}
		if _, e = store.DB().Exec(`UPDATE calendar_deliveries SET lease_until=0 WHERE id=$1`, inactiveJob); e != nil {
			t.Fatal(e)
		}
		waitBackground(func() bool {
			var state string
			return store.DB().QueryRow(`SELECT state FROM calendar_deliveries WHERE id=$1`, inactiveJob).Scan(&state) == nil && state == "done"
		})
		var recoveredNode string
		var recoveredGeneration int64
		if e = store.DB().QueryRow(`SELECT node_id,generation FROM dynamic_cluster_accounts WHERE account_id=$1`, mailcluster.Account(inactive.ID)).Scan(&recoveredNode, &recoveredGeneration); e != nil || recoveredNode != "backend-b" || recoveredGeneration != 2 {
			t.Fatalf("inactive user recovery: %s %d %v", recoveredNode, recoveredGeneration, e)
		}
		current, err := directory.Resolve(ctx, mailcluster.Account(mailUsers[0].ID))
		if err != nil || current.NodeID != "backend-b" || current.Generation != old.Generation+1 {
			t.Fatalf("mailbox failover: %+v %v", current, err)
		}
		request, _ := http.NewRequest("GET", base+"/api/v1/mail/mailboxes", nil)
		request.Header.Set("Authorization", "Bearer "+tokens[0])
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("mailbox unavailable after failover: %d", response.StatusCode)
		}
		if code, body := requestAPI("PUT", "/api/v1/files/content?path=retained.txt", "retained file", map[string]string{"If-None-Match": "*"}); code < 200 || code >= 300 {
			t.Fatalf("file service write: %d %s", code, body)
		}
		fileRoute, e := directory.Resolve(ctx, filesKey)
		if e != nil || fileRoute.NodeID != "backend-b" {
			t.Fatalf("independent file owner: %+v %v", fileRoute, e)
		}
		if code, body := requestAPI("PUT", "/dav/files/native.txt", "native DAV", map[string]string{"If-None-Match": "*"}); code < 200 || code >= 300 {
			t.Fatalf("file DAV write: %d %s", code, body)
		}
		code, uploadBody := requestAPI("POST", "/api/v1/files/uploads", `{"path":"resumed.bin","size":6}`, nil)
		var upload struct {
			ID string `json:"id"`
		}
		if code != 201 || json.Unmarshal(uploadBody, &upload) != nil || upload.ID == "" {
			t.Fatalf("resumable upload creation: %d %s", code, uploadBody)
		}
		if code, body := requestAPI("PATCH", "/api/v1/files/uploads/"+upload.ID, "abc", map[string]string{"Upload-Offset": "0"}); code != 200 {
			t.Fatalf("initial upload chunk: %d %s", code, body)
		}
		_, peerTLS, err := cluster.LoadTLS(b.Cluster.CertFile, b.Cluster.KeyFile, b.Cluster.CAFile)
		if err != nil {
			t.Fatal(err)
		}
		peer := mailcluster.NewClient(peerTLS)
		defer peer.CloseIdleConnections()
		box, err := store.GetMailbox(ctx, mailUsers[1].ID, "INBOX")
		if err != nil {
			t.Fatal(err)
		}
		messages, err := store.ListMessages(ctx, box.ID)
		if err != nil || len(messages) != 4 {
			t.Fatal("recipient data missing")
		}
		for _, test := range []struct {
			route  cluster.Route
			op     mailstore.Operation
			status int
		}{
			{old, mailstore.Operation{Kind: "delete", Path: messages[0].FilePath}, 409},
			{current, mailstore.Operation{Kind: "delete", Path: messages[0].FilePath}, 403},
		} {
			packet, _ := json.Marshal(map[string]any{"route": test.route, "operation": test.op})
			r, err := peer.Post(b.Cluster.Endpoint+mailcluster.Prefix+"fs", "application/json", bytes.NewReader(packet))
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
			if r.StatusCode != test.status {
				t.Fatalf("unsafe routed operation: %d want %d", r.StatusCode, test.status)
			}
		}
		if _, err = os.Stat(filepath.Join(b.Mailstore.Root, messages[0].FilePath)); err != nil {
			t.Fatalf("cross-account file was changed: %v", err)
		}
		_, frontTLS, err := cluster.LoadTLS(front.Cluster.CertFile, front.Cluster.KeyFile, front.Cluster.CAFile)
		if err != nil {
			t.Fatal(err)
		}
		frontClient := mailcluster.NewClient(frontTLS)
		defer frontClient.CloseIdleConnections()
		packet, _ := json.Marshal(map[string]any{"route": current, "operation": mailstore.Operation{Kind: "ensure-user", Email: mailUsers[0].Email}})
		r, err := frontClient.Post(b.Cluster.Endpoint+mailcluster.Prefix+"fs", "application/json", bytes.NewReader(packet))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 403 {
			t.Fatalf("frontend obtained backend filesystem privileges: %d", r.StatusCode)
		}
		// Restart the fenced first node with a new incarnation, then fail the
		// active file owner. NFS bytes and upload offsets must survive takeover.
		a2 := makeConfig("backend", "backend-a")
		runA2 := start(a2)
		wait(func() bool {
			nodes, e := directory.Nodes(ctx)
			if e != nil {
				return false
			}
			for _, node := range nodes {
				if node.ID == "backend-a" && node.State == "ready" && node.Incarnation != old.Incarnation {
					return true
				}
			}
			return false
		})
		runB.stop()
		select {
		case <-runB.done:
		case <-time.After(10 * time.Second):
			t.Fatal("file owner did not stop")
		}
		if _, e = store.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1`, fileRoute.NodeID); e != nil {
			t.Fatal(e)
		}
		if code, _ := requestAPI("GET", "/api/v1/files/content?path=retained.txt", "", nil); code != 503 {
			t.Fatalf("file request bypassed fencing: %d", code)
		}
		if e = directory.Fence(ctx, fileRoute.NodeID, fileRoute.Incarnation, "test: old file owner stopped; real VM fencing tested separately"); e != nil {
			t.Fatal(e)
		}
		for _, entry := range []struct{ path, body string }{{"/api/v1/files/content?path=retained.txt", "retained file"}, {"/dav/files/native.txt", "native DAV"}} {
			if code, body := requestAPI("GET", entry.path, "", nil); code != 200 || string(body) != entry.body {
				t.Fatalf("retained file after failover: %d %s", code, body)
			}
		}
		newFiles, e := directory.Resolve(ctx, filesKey)
		if e != nil || newFiles.NodeID != "backend-a" || newFiles.Generation != fileRoute.Generation+1 {
			t.Fatalf("file group failover: %+v %v", newFiles, e)
		}
		if code, body := requestAPI("PATCH", "/api/v1/files/uploads/"+upload.ID, "def", map[string]string{"Upload-Offset": "3"}); code != 200 {
			t.Fatalf("resumed upload chunk: %d %s", code, body)
		}
		if code, body := requestAPI("POST", "/api/v1/files/uploads/"+upload.ID+"/complete", "", nil); code != 200 {
			t.Fatalf("resumed upload commit: %d %s", code, body)
		}
		if code, body := requestAPI("GET", "/api/v1/files/content?path=resumed.bin", "", nil); code != 200 || string(body) != "abcdef" {
			t.Fatalf("resumed upload bytes: %d %s", code, body)
		}

		if err := journal.Publish(ctx, mailUsers[1].ID, notify.Event{ID: "runtime-replayed-notice", Kind: notify.KindSystem, Title: "Persisted during reconnect"}); err != nil {
			t.Fatal(err)
		}
		resumedStream, resumedReader := openNotices(notificationCursor)
		if id := readNotice(resumedReader, "runtime-replayed-notice"); id == notificationCursor {
			t.Fatal("replay cursor did not advance")
		}
		resumedStream.Body.Close()
		runA2.stop()
		select {
		case <-runA2.done:
		case <-time.After(10 * time.Second):
			t.Fatal("last backend did not stop")
		}
		if _, err := store.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1`, a2.Cluster.NodeID); err != nil {
			t.Fatal(err)
		}
		if code, _ := requestAPI("GET", "/readyz", "", nil); code != 503 {
			t.Fatalf("readiness without backends: %d", code)
		}
		if code, _ := requestAPI("GET", "/healthz", "", nil); code != 200 {
			t.Fatalf("frontend liveness without backends: %d", code)
		}
		if code, _ := requestAPI("GET", "/", "", nil); code != 200 {
			t.Fatalf("frontend shell without backends: %d", code)
		}

	}
}

func TestClusterWorkspaceRejectsMissingOrWrongVolume(t *testing.T) {
	root := t.TempDir()
	c := config.Default()
	c.Mailstore.Root = filepath.Join(root, "maildir")
	c.Cluster.VolumeID = "expected-volume"
	if checkClusterVolume(c) == nil {
		t.Fatal("missing shared-volume marker accepted")
	}
	marker := filepath.Join(root, ".cluster-volume-id")
	if err := os.WriteFile(marker, []byte("wrong-volume\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if checkClusterVolume(c) == nil {
		t.Fatal("wrong shared-volume marker accepted")
	}
	if err := os.WriteFile(marker, []byte("expected-volume\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkClusterVolume(c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.Mailstore.Root); !os.IsNotExist(err) {
		t.Fatalf("volume probe created Maildir: %v", err)
	}
}

func TestClusterBootstrapExamplesLoad(t *testing.T) {
	for _, role := range []string{"frontend", "backend"} {
		c, err := config.Load(filepath.Join("..", "..", "deploy", "cluster", role+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if c.Cluster.Role != role {
			t.Fatalf("unexpected example role: %s", c.Cluster.Role)
		}
	}
}
