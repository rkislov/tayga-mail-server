package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
)

// Store ratios, so a saved layout adapts to a different display.
func (d *desk) split(key string, ratio float64, left, right obj) *container.Split {
	horizontal := key != "phone.rows"
	s := container.NewHSplit(left, right)
	if !horizontal {
		s = container.NewVSplit(left, right)
	}
	if d.splits == nil {
		d.splits = map[string]*container.Split{}
	}
	if old := d.splits[key]; old != nil {
		ratio = old.Offset
	} else {
		ratio = fyne.CurrentApp().Preferences().FloatWithFallback("split."+key, ratio)
	}
	s.Offset = max(.05, min(.95, ratio))
	d.splits[key] = s
	return s
}
func (d *desk) saveColumns() {
	for k, s := range d.splits {
		fyne.CurrentApp().Preferences().SetFloat("split."+k, s.Offset)
	}
	d.splits = nil
}
