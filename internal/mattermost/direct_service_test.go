// SPDX-License-Identifier: Apache-2.0
package mattermost

import (
	"context"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
)

type directClassStore struct {
	storage.Driver
	reads int
}

func (s *directClassStore) GetServiceClass(ctx context.Context, id string) (*storage.ServiceClass, error) {
	s.reads++
	return s.Driver.GetServiceClass(ctx, id)
}

func TestDirectRecipientServiceClass(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	actor, peer := f.users[0], f.users[2]
	class, err := f.store.CreateServiceClass(ctx, &storage.ServiceClass{TenantID: actor.TenantID, Name: "Chat access", Config: `{"features":{"mattermost":true}}`})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range f.users[1:3] {
		if err := f.store.UpdateUserServiceClass(ctx, u.ID, class.ID); err != nil {
			t.Fatal(err)
		}
	}
	store := &directClassStore{Driver: f.store}
	f.api.chat = chat.New(store)
	lookup := "/users/email/CHARLIE%40example.com"
	ids := []string{chat.ID(peer.ID), chat.ID(actor.ID)}
	token := f.tokens[0]
	if got := f.call(t, "GET", lookup, token, nil, 200); got["id"] != ids[0] || store.reads != 1 {
		t.Fatalf("wrong recipient or extra class reads: id=%v reads=%d", got["id"], store.reads)
	}
	// Revoke between the email lookup and POST, including for a client
	// that has retained the recipient ID from a previous session.
	class.Config = `{"features":{"mattermost":false}}`
	if err := f.store.UpdateServiceClass(ctx, class); err != nil {
		t.Fatal(err)
	}
	f.call(t, "POST", "/channels/direct", token, ids, 404)
	f.call(t, "GET", lookup, token, nil, 404)
	f.call(t, "GET", "/users/email/absent%40example.com", token, nil, 404)
	if store.reads != 3 {
		t.Fatalf("want one class read per matching recipient, got %d", store.reads)
	}
	channels, err := f.api.chat.Channels(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range channels {
		if c.Kind == "D" {
			t.Fatal("created a direct channel despite revoked access")
		}
	}
	// Existing directory behavior for other uses stays independent of DMs.
	f.call(t, "GET", "/users/username/charlie", token, nil, 200)
	if err := f.store.UpdateUserServiceClass(ctx, peer.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.call(t, "GET", lookup, token, nil, 200)
	f.call(t, "POST", "/channels/direct", token, ids, 201)
}

func TestDirectRecipientServiceClassSpecialAccounts(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	actor := f.users[0]
	class, err := f.store.CreateServiceClass(ctx, &storage.ServiceClass{TenantID: actor.TenantID, Name: "No chat", Config: `{"features":{"mattermost":false}}`})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"bot", "federated"} {
		target, err := f.store.CreateUser(ctx, &storage.User{
			TenantID: actor.TenantID, DomainID: actor.DomainID, LocalPart: source, Email: source + "@example.com",
			AuthSource: source, ServiceClassID: class.ID, Enabled: source == "bot",
		})
		if err != nil {
			t.Fatal(err)
		}
		emailStatus, directStatus := 200, 201
		if source == "federated" {
			// A remote user without a shared channel stays hidden and the
			// existing explicit restriction on federated DMs still applies.
			emailStatus, directStatus = 404, 403
		}
		f.call(t, "GET", "/users/email/"+target.Email, f.tokens[0], nil, emailStatus)
		f.call(t, "POST", "/channels/direct", f.tokens[0], []string{chat.ID(actor.ID), chat.ID(target.ID)}, directStatus)
	}
}
