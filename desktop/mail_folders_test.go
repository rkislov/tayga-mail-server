package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"testing"
)

func TestFolderTreeBranches(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	boxes := []mailbox{
		{ID: "year", Name: "Archive/2025", Unread: 3},
		{ID: "parent", Name: "Archive", Role: "archive"},
		{ID: "nested", Name: "Archive/2025/Июнь"},
		{ID: "first", Name: "Archive/2025 (shared)", OwnerID: "u1", Owner: "one@desktop.test", Shared: true},
		{ID: "second", Name: "Archive/2025 (shared)", OwnerID: "u2", Owner: "two@desktop.test", Shared: true},
		{ID: "missing", Name: "Проекты/Декабрь"},
	}
	tree := newFolderTree(boxes, nil)
	if len(tree.roots) != 4 || tree.nodes[0].parent != tree.nodes[1] || tree.nodes[2].breadcrumb() != "Архив › 2025 › Июнь" || tree.nodes[3].parent == tree.nodes[4].parent {
		t.Fatal("branch hierarchy")
	}
	w := a.NewWindow("Folders")
	defer w.Close()
	w.SetPadded(false)
	w.Resize(fyne.NewSize(340, 470))
	w.SetContent(tree.list)
	w.Show()
	var ids []int
	tree.open = func(i int) { ids = append(ids, i) }
	test.TapCanvas(w.Canvas(), fyne.NewPos(90, 14))
	if len(ids) != 1 || ids[0] != 1 {
		t.Fatal("root not opened", ids)
	}
	before := len(tree.visible)
	test.TapCanvas(w.Canvas(), fyne.NewPos(15, 14))
	if len(tree.visible) != before-2 || len(ids) != 1 {
		t.Fatal("disclosure navigated or did not close", len(tree.visible), ids)
	}
	test.TapCanvas(w.Canvas(), fyne.NewPos(15, 14))
	if len(tree.visible) != before || len(ids) != 1 {
		t.Fatal("branch did not reopen")
	}
	test.TapCanvas(w.Canvas(), fyne.NewPos(100, 50))
	if len(ids) != 2 || ids[1] != 0 {
		t.Fatal("child", ids)
	}
	tree.toggle(tree.roots[0])
	tree.toggle(tree.roots[0])
	if tree.active != tree.nodes[0] || len(ids) != 2 {
		t.Fatal("lost selection")
	}
	tree.toggle(tree.roots[0])
	saved := newFolderTree(boxes, tree.closed)
	if len(saved.visible) != before-2 {
		t.Fatal("forgot state")
	}
	tree.filter("июнь")
	if len(tree.visible) != 1 || tree.visible[0].index != 2 {
		t.Fatal("filter")
	}
	tree.filter("")
	tree.selectFolder(2)
	if len(ids) != 3 || ids[2] != 2 {
		t.Fatal("restore", ids)
	}
}
