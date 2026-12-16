package main

import (
	"context"
	"encoding/binary"
	"os"
	"reflect"
	"strings"
	"testing"
)

func sampleRule() mailRule {
	return mailRule{Name: "Проекты отдела", Match: "any", Enabled: true, Stop: true, Action: "fileinto", Folder: "Проекты", Conditions: []ruleCondition{{"Subject", "contains", "Проект"}, {"From", "is", "office@desktop.test"}}}
}
func TestRuleRoundTrip(t *testing.T) {
	r := sampleRule()
	r.Conditions[0].Op = "not_contains"
	r.Conditions[0].Value = `a"b\c`
	body, err := ruleScript([]mailRule{r})
	if err != nil || !strings.Contains(body, `if anyof (not header :contains :comparator "i;ascii-casemap" "Subject" "a\"b\\c", header :is`) {
		t.Fatal(body, err)
	}
	parsed, err := (ruleSnapshot{Script: body}).parse()
	if err != nil || len(parsed) != 1 || !reflect.DeepEqual(parsed[0], r) {
		t.Fatal(parsed, err)
	}
	for _, bad := range []string{"keep;", body + "discard;\n", strings.Replace(body, "anyof", "allof", 1)} {
		if _, err := (ruleSnapshot{Script: bad}).parse(); err == nil {
			t.Fatal("overwriting modified script")
		}
	}
	r.Enabled = false
	if body, err = ruleScript([]mailRule{r}); err != nil || !strings.HasSuffix(body, "\nkeep;\n") {
		t.Fatal(body, err)
	}
	for _, v := range []string{"\r", "\n", "\x00", "\x7f"} {
		r.Folder = "Archive" + v
		if _, err := ruleScript([]mailRule{r}); err == nil {
			t.Fatal("control")
		}
	}
}
func TestVoiceStream(t *testing.T) {
	for _, b := range [][]byte{nil, make([]byte, 44), make([]byte, 90)} {
		if _, err := voicePCM(b); err == nil {
			t.Fatal("corrupt")
		}
	}
	done := false
	data := voiceStream([]byte{1, 2, 3, 4, 5, 6}, func() { done = true })
	b := make([]byte, 4)
	data(b, nil, 2)
	if b[3] != 4 {
		t.Fatal(b)
	}
	data(b, nil, 2)
	if b[0] != 5 || b[2] != 0 || done {
		t.Fatal(b)
	}
	data(b, nil, 2)
	if !done || binary.LittleEndian.Uint32(b) != 0 {
		t.Fatal(b)
	}
	if voiceID.MatchString("../me") {
		t.Fatal("unsafe id")
	}
}
func TestLocalAccountTools(t *testing.T) {
	if os.Getenv("TAYGA_DESKTOP_PHONE_FIXTURE") != "1" {
		t.Skip("requires isolated fixture")
	}
	ctx := t.Context()
	c := newClient(ctx, testVault(t), account{Origin: "http://127.0.0.1:38962"})
	if _, err := c.login("anna@desktop.test", "demo-local-only", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.verify(); err != nil {
		t.Fatal(err)
	}
	voices, err := c.voices(ctx)
	if err != nil || len(voices) == 0 {
		t.Fatal("voicemail", err)
	}
	pcm, err := c.voice(ctx, voices[0].ID)
	if err != nil || len(pcm) != 48000 {
		t.Fatal("wav", err)
	}
	if _, err = c.authorized("PUT", api+"me/avatar", avatarBytes(asset("tayga.png").Content())); err != nil {
		t.Fatal("upload", err)
	}
	b, err := c.authorized("GET", api+"me/avatar", nil)
	if err != nil || circlePhoto(b) == nil {
		t.Fatal("avatar", err)
	}
	peer := newClient(ctx, testVault(t), account{Origin: c.Origin})
	if _, err := peer.login("boris@desktop.test", "demo-local-only", "", ""); err != nil {
		t.Fatal(err)
	}
	if peer.fetchPhoto(ctx, directoryPhotoPath("anna@desktop.test")) == nil {
		t.Fatal("directory photo of another test account")
	}
	if _, err = c.authorized("DELETE", api+"me/avatar", nil); err != nil {
		t.Fatal(err)
	}
	before, err := c.ruleState()
	if err != nil {
		t.Fatal(err)
	}
	r := sampleRule()
	r.Name = "Почта проектов"
	if before.Script != "" {
		before, err = c.putRules(before, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	saved, err := c.putRules(before, []mailRule{r})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.putRules(before, nil); err == nil {
		t.Fatal("stale update")
	}
	current, err := c.ruleState()
	if err != nil || current != saved {
		t.Fatal(current, err)
	}
	r.Enabled = false
	disabled, err := c.putRules(saved, []mailRule{r})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.putRules(disabled, []mailRule{sampleRule()}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.voice(context.Background(), "../x"); err == nil {
		t.Fatal("traversal")
	}
}
