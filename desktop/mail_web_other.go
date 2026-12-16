//go:build !darwin

package main

import "fyne.io/fyne/v2"

const nativeMailHTML = false

func canFormatMail(w fyne.Window) bool                                     { return false }
func (d *desk) attachLetter(slot obj, markup string, fallback func()) bool { return false }
