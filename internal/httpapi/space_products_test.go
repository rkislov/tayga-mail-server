package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestSpaceProductParentAndRecovery(t *testing.T) {
	f, space, _ := newSpaceFixture(t)
	ctx := context.Background()
	user, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	another, err := f.s.store.SaveFileSpace(ctx, user.ID, &storage.FileSpace{TenantID: user.TenantID, Name: "Another", Kind: "project"})
	if err != nil {
		t.Fatal(err)
	}
	board := storage.SpaceProduct{TenantID: user.TenantID, DomainID: user.DomainID, SpaceID: space.ID, Kind: "boards", ItemID: strings.Repeat("b", 27)}
	child := storage.SpaceProduct{TenantID: user.TenantID, DomainID: user.DomainID, SpaceID: space.ID, Kind: "playbooks", ItemID: strings.Repeat("p", 26), BoardID: board.ItemID}
	direct := child
	direct.ItemID = strings.Repeat("d", 26)
	direct.BoardID = ""
	if err = f.s.store.SetSpaceProduct(ctx, user.ID, child); !errors.Is(err, storage.ErrFileSpaceInvalid) {
		t.Fatalf("missing parent: %v", err)
	}
	for _, p := range []storage.SpaceProduct{board, child, direct} {
		if err = f.s.store.SetSpaceProduct(ctx, user.ID, p); err != nil {
			t.Fatal(err)
		}
	}
	moved := board
	moved.SpaceID = another.ID
	if err = f.s.store.SetSpaceProduct(ctx, user.ID, moved); !errors.Is(err, storage.ErrFileSpaceConflict) {
		t.Fatalf("moved board with child: %v", err)
	}
	wrong := child
	wrong.SpaceID = another.ID
	if err = f.s.store.SetSpaceProduct(ctx, user.ID, wrong); !errors.Is(err, storage.ErrFileSpaceInvalid) {
		t.Fatalf("foreign board accepted: %v", err)
	}
	wrong = direct
	wrong.DomainID = storage.NewID()
	if err = f.s.store.SetSpaceProduct(ctx, user.ID, wrong); !errors.Is(err, storage.ErrFileSpaceForbidden) {
		t.Fatalf("scope change accepted: %v", err)
	}
	old, err := f.s.store.SnapshotFileSpace(ctx, space.ID)
	if err != nil || len(old.Products) != 3 {
		t.Fatal(old, err)
	}
	for _, p := range []storage.SpaceProduct{child, direct, board} {
		p.SpaceID = ""
		p.BoardID = ""
		if err = f.s.store.SetSpaceProduct(ctx, user.ID, p); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.s.store.RestoreFileSpaceSnapshot(ctx, old, storage.NewID()); err != nil {
		t.Fatal(err)
	}
	links, err := f.s.store.ListSpaceProducts(ctx, space.ID, user.TenantID, user.DomainID)
	if err != nil || len(links) != 3 {
		t.Fatal(links, err)
	}
	if links[2] != child {
		t.Fatalf("parent not recovered: %#v", links)
	}
	if err = f.s.store.RemoveDeletedSpaceProduct(ctx, board); err != nil {
		t.Fatal(err)
	}
	links, err = f.s.store.ListSpaceProducts(ctx, space.ID, user.TenantID, user.DomainID)
	if err != nil || len(links) != 2 || links[1].ItemID != child.ItemID || links[1].BoardID != "" {
		t.Fatal(links, err)
	}

}
