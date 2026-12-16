// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/sieve"
	"github.com/tayga/tms/internal/storage"
)

func TestInboxRulesRoundTripExecutionAndAtomicity(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	if err := h.ensureStandardMailFolders(ctx, u); err != nil {
		t.Fatal(err)
	}
	run := func(op, body string) string {
		t.Helper()
		out, e := h.inboxRulesEWS(ctx, u, op, "<"+op+">"+body+"</"+op+">")
		if e != nil {
			t.Fatal(e)
		}
		requireXML(t, out)
		return out
	}
	rule := `<Rule><DisplayName>Работа</DisplayName><Priority>1</Priority><IsEnabled>true</IsEnabled><Conditions><ContainsSubjectStrings><String>ВСТРЕЧА</String></ContainsSubjectStrings></Conditions><Exceptions><FromAddresses><Address><EmailAddress>skip@example.com</EmailAddress></Address></FromAddresses></Exceptions><Actions><MoveToFolder><DistinguishedFolderId Id="junkemail"/></MoveToFolder><MarkAsRead>true</MarkAsRead><StopProcessingRules>true</StopProcessingRules></Actions></Rule>`
	out := run("UpdateInboxRules", "<Operations><CreateRuleOperation>"+rule+"</CreateRuleOperation></Operations>")
	if !strings.Contains(out, "NoError") {
		t.Fatal(out)
	}
	listed := run("GetInboxRules", "")
	id := extractTag(listed, "RuleId")
	if id == "" || !strings.Contains(listed, "Работа") {
		t.Fatal(listed)
	}
	saved, err := st.GetInboxRules(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	custom := `require "fileinto"; fileinto "Archive";`
	for _, test := range []struct{ from, subject, folder string }{{"a@example.com", "встреча завтра", "Junk"}, {"skip@example.com", "встреча завтра", "Archive"}, {"a@example.com", "hello", "Archive"}} {
		raw := []byte("From: " + test.from + "\r\nTo: " + u.Email + "\r\nSubject: " + test.subject + "\r\n\r\nbody\r\n")
		result, e := sieve.ExecuteScripts([]string{saved.Script, custom}, test.from, u.Email, u.Email, raw)
		if e != nil {
			t.Fatal(e)
		}
		if len(result.Deliveries) != 1 || result.Deliveries[0].Mailbox != test.folder {
			t.Fatalf("%+v %s", result, saved.Script)
		}
		if test.folder == "Junk" && !storage.HasFlag(strings.Join(result.Deliveries[0].Flags, " "), `\Seen`) {
			t.Fatal(result)
		}
	}
	bad := strings.Replace(rule, "<StopProcessingRules>true</StopProcessingRules>", "<ForwardToRecipients><Address><EmailAddress>x@outside.example</EmailAddress></Address></ForwardToRecipients>", 1)
	out = run("UpdateInboxRules", "<Operations><DeleteRuleOperation><RuleId>"+id+"</RuleId></DeleteRuleOperation><CreateRuleOperation>"+bad+"</CreateRuleOperation></Operations>")
	if !strings.Contains(out, "ErrorInboxRulesValidationError") {
		t.Fatal(out)
	}
	if after, _ := st.GetInboxRules(ctx, u.ID); after != saved {
		t.Fatal("partial update persisted")
	}
	if e := st.SaveInboxRules(ctx, u.ID, saved.Revision-1, "[]", ""); e != storage.ErrRulesConflict {
		t.Fatal("stale write accepted", e)
	}
	if out = run("GetInboxRules", "<MailboxSmtpAddress>other@example.com</MailboxSmtpAddress>"); !strings.Contains(out, "ErrorAccessDenied") {
		t.Fatal(out)
	}
	changed := strings.Replace(rule, "<DisplayName>", "<RuleId>"+id+"</RuleId><DisplayName>", 1)
	changed = strings.Replace(changed, "<IsEnabled>true", "<IsEnabled>false", 1)
	if out = run("UpdateInboxRules", "<Operations><SetRuleOperation>"+changed+"</SetRuleOperation></Operations>"); !strings.Contains(out, "NoError") {
		t.Fatal(out)
	}
	if out = run("UpdateInboxRules", "<Operations><DeleteRuleOperation><RuleId>"+id+"</RuleId></DeleteRuleOperation></Operations>"); !strings.Contains(out, "NoError") {
		t.Fatal(out)
	}
	if out = run("GetInboxRules", ""); strings.Contains(out, id) {
		t.Fatal(out)
	}
}

func TestInboxRulesDeliverAfterFolderRename(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	if err := h.ensureStandardMailFolders(ctx, u); err != nil {
		t.Fatal(err)
	}
	create := func(name string) *storage.Mailbox {
		t.Helper()
		path, err := eas.ms.EnsureFolder(u.Email, name)
		if err != nil {
			t.Fatal(err)
		}
		mb, err := st.EnsureMailbox(ctx, u.ID, name, path)
		if err != nil {
			t.Fatal(err)
		}
		return mb
	}
	rename := func(mb *storage.Mailbox, name string) {
		t.Helper()
		if err := eas.ms.RenameFolder(u.Email, mb.Name, name); err != nil {
			t.Fatal(err)
		}
		path, err := eas.ms.EnsureFolder(u.Email, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RenameMailbox(ctx, u.ID, mb.Name, name, path); err != nil {
			t.Fatal(err)
		}
	}
	moved, copied := create("Reports"), create("Copies")
	const personal = `require "fileinto"; fileinto "Reports";`
	if _, err := st.PutSieveScript(ctx, u.ID, "personal", personal); err != nil {
		t.Fatal(err)
	}
	if err := st.SetActiveSieveScript(ctx, u.ID, "personal"); err != nil {
		t.Fatal(err)
	}
	req := `<UpdateInboxRules><Operations>
		<CreateRuleOperation><Rule><DisplayName>Disabled</DisplayName><Priority>1</Priority><IsEnabled>false</IsEnabled>
		<Actions><Delete>true</Delete></Actions></Rule></CreateRuleOperation>
		<CreateRuleOperation><Rule><DisplayName>Reports</DisplayName><Priority>2</Priority><IsEnabled>true</IsEnabled>
		<Conditions><ContainsSubjectStrings><String>Reports</String></ContainsSubjectStrings></Conditions>
		<Actions><MoveToFolder><FolderId Id="` + moved.ID + `"/></MoveToFolder>
		<CopyToFolder><FolderId Id="` + copied.ID + `"/></CopyToFolder>
		<StopProcessingRules>true</StopProcessingRules></Actions></Rule></CreateRuleOperation>
		<CreateRuleOperation><Rule><DisplayName>Fallback</DisplayName><Priority>3</Priority><IsEnabled>true</IsEnabled>
		<Conditions><ContainsSubjectStrings><String>Fallback</String></ContainsSubjectStrings></Conditions>
		<Actions><Delete>true</Delete><StopProcessingRules>true</StopProcessingRules></Actions></Rule></CreateRuleOperation>
		</Operations></UpdateInboxRules>`
	if out, err := h.inboxRulesEWS(ctx, u, "UpdateInboxRules", req); err != nil || !strings.Contains(out, "NoError") {
		t.Fatalf("UpdateInboxRules: %s (%v)", out, err)
	}
	before, err := st.GetInboxRules(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	rename(moved, `Отчёты "А"`)
	rename(copied, "INBOX.Копии")
	reused := create("Reports") // another folder now has the original name
	engine := sieve.New(st, eas.ms, slog.Default())
	deliver := func(subject, id string) []byte {
		t.Helper()
		raw := []byte("From: sender@example.com\r\nTo: " + u.Email + "\r\nSubject: " + subject + "\r\nMessage-ID: " + id + "\r\n\r\nbody\r\n")
		if err := engine.Deliver(ctx, u, "sender@example.com", u.Email, raw, id); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	verify := func(mb *storage.Mailbox, want []byte) {
		t.Helper()
		msgs, err := st.ListMessages(ctx, mb.ID)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("mailbox %s: got %d messages, want one (%v)", mb.ID, len(msgs), err)
		}
		raw, err := eas.ms.Read(msgs[0].FilePath)
		if err != nil || !bytes.Equal(raw, want) {
			t.Fatalf("mailbox %s: unexpected Maildir message (%v)", mb.ID, err)
		}
	}
	managed := deliver("Reports", "<managed@example.com>")
	verify(moved, managed)
	verify(copied, managed)
	if _, err := st.GetMailbox(ctx, u.ID, "Copies"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("obsolete copy folder recreated: %v", err)
	}
	verify(reused, deliver("Other", "<personal@example.com>"))
	// A removed destination invalidates only its own rule. Creating a
	// same-named folder must not re-enable it with a different identity.
	if err := st.DeleteMailbox(ctx, u.ID, "INBOX.Копии"); err != nil {
		t.Fatal(err)
	}
	create("Copies")
	trash, err := st.GetMailbox(ctx, u.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	verify(trash, deliver("Reports Fallback", "<fallback@example.com>"))
	verify(moved, managed)
	if active, err := st.GetActiveSieveScript(ctx, u.ID); err != nil || active.Script != personal {
		t.Fatalf("personal Sieve script changed: %v", err)
	}
	if after, err := st.GetInboxRules(ctx, u.ID); err != nil || after != before {
		t.Fatalf("delivery changed the stored Outlook rules: %v", err)
	}
}
