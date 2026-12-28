// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

// Check all 256 wire codes against the independent MS-OXCROPS 2.2.2 catalog.
// An invalid handle gives a ROP error or an incomplete parse for a known
// request. Only an unknown opcode rejects the chain with ecNotSupported.
// This checks dispatch, not successful execution of an operation.
func TestMAPIROPCatalog(t *testing.T) {
	doc, err := os.ReadFile("../../docs/flowsync-rops.md")
	if err != nil {
		t.Fatal(err)
	}
	type entry struct{ name, section, state string }
	catalog := map[byte]entry{}
	pattern := regexp.MustCompile("(?m)^\\| 0x([0-9A-F]{2}) \\| (Rop\\w+) \\| (2\\.2\\.[0-9.]+) \\| (Есть|Нет|Ответ) \\|$")
	for _, m := range pattern.FindAllStringSubmatch(string(doc), -1) {
		n, _ := strconv.ParseUint(m[1], 16, 8)
		if _, ok := catalog[byte(n)]; ok {
			t.Fatalf("duplicate 0x%02X", n)
		}
		catalog[byte(n)] = entry{m[2], m[3], m[4]}
	}
	if len(catalog) != 130 {
		t.Fatalf("got %d entries, check MS-OXCROPS revision", len(catalog))
	}
	if file := os.Getenv("TAYGA_MS_OXCROPS_TXT"); file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		re := regexp.MustCompile("(?m)^[ \\t]*0x([0-9A-F]{2})[ \\t]+(Rop\\w+)[ \\t]+(2\\.2\\.[0-9.]+)[ \\t\\r]*$")
		seen := map[byte]bool{}
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			id, _ := strconv.ParseUint(m[1], 16, 8)
			e := catalog[byte(id)]
			if seen[byte(id)] || e.name != m[2] || e.section != m[3] {
				t.Errorf("MS-OXCROPS row %s disagrees with %+v", m[0], e)
			}
			seen[byte(id)] = true
		}
		if len(seen) != len(catalog) {
			t.Fatalf("MS-OXCROPS PDF has %d IDs, catalog has %d", len(seen), len(catalog))
		}
	}
	for i := range 256 {
		id := byte(i)
		e := catalog[id]
		reply := id == 0x2a || id == 0x6e || id == 0xf9 || id == 0xff
		if reply != (e.state == "Ответ") {
			t.Errorf("0x%02X wrong direction", id)
		}
		b := mapiROPBatch{indices: make([]byte, 4), user: &storage.User{ID: "test"}}
		b.tree = &mapiFolderTree{}
		b.handles = map[uint32]mapiObject{}
		r := mapiReader{data: []byte{id, 0, 0}}
		out, status := b.operation(t.Context(), &r, time.Unix(1, 0), 32768)
		dispatched := status != mapiNotSupported || out != nil
		if dispatched != (e.state == "Есть") {
			t.Errorf("0x%02X %s: dispatched=%v, catalog=%q", id, e.name, dispatched, e.state)
		}
	}
}
