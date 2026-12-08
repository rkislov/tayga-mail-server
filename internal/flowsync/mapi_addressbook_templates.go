// SPDX-License-Identifier: Apache-2.0
package flowsync

import "encoding/binary"

const nspiSMTPTemplateDN = "/o=Tayga/ou=FlowSync/cn=Templates/cn=SMTP"

func nspiSpecialTable(q nspiRequest, d *nspiDirectory) []byte {
	page := uint32(1252)
	locale := uint32(0)
	if q.stat != nil {
		page = nspiEncoding(q.stat.codePage)
		locale = q.stat.templateLocale
	}
	if q.flags&4 != 0 && q.flags&2 == 0 {
		page = 1200
	}
	if !nspiCodePageOK(page) || q.flags&2 != 0 && page == 1200 {
		return nspiWireError("GetSpecialTable", nspiInvalidCodePage, page)
	}

	var rows [][]nspiTaggedValue
	version := uint32(1)
	if q.flags&2 != 0 {
		rows = append(rows, nspiCreationTemplateRow(page))
	} else if d.gal {
		version = 2
		name := "Global Address List"
		if locale&0x3ff == 0x19 && page != 1252 {
			name = "Глобальный список адресов"
		}
		kind := uint16(0x001e)
		if page == 1200 {
			kind = 0x001f
		}
		rows = append(rows, []nspiTaggedValue{
			{0x0fff0102, nspiBinary(nspiPermanentID("/", 0x100))},
			{0x36000003, mapiWords(9)}, // Recipients, read-only container.
			{0x30050003, mapiWords(0)},
			{0xfffd0003, mapiWords(nspiGAL)},
			{0x30010000 | uint32(kind), nspiString(name, kind, page)},
			{0xfffb000b, []byte{0}}, // Recipients are managed through Tayga.
		})
	}
	out := mapiWords(0, 0, page)
	if q.flags&2 == 0 {
		out = binary.LittleEndian.AppendUint32(append(out, 0xff), version)
		if q.hasVersion && q.version == version {
			return nspiAppendAux(append(out, 0))
		}
	} else {
		out = append(out, 0)
	}
	out = binary.LittleEndian.AppendUint32(append(out, 0xff), uint32(len(rows)))
	for _, row := range rows {
		out = nspiAppendTaggedValues(out, row)
	}
	return nspiAppendAux(out)
}

func nspiCreationTemplateRow(page uint32) []nspiTaggedValue {
	return []nspiTaggedValue{
		{0x3002001e, nspiString("SMTP", 0x001e, page)},
		{0x3001001e, nspiString("Internet address", 0x001e, page)},
		{0x39000003, mapiWords(6)},
		{0x0fff0102, nspiBinary(nspiPermanentID(nspiSMTPTemplateDN, 6))},
		{0x30050003, mapiWords(0)},
		{0x3609000b, []byte{1}},
		{0x0ff60102, nspiBinary(mapiWords(1))},
	}
}

func nspiTemplateInfo(q nspiRequest) []byte {
	page := nspiEncoding(q.codePage)
	if !nspiCodePageOK(q.codePage) || page == 1200 {
		return nspiWireError("GetTemplateInfo", nspiInvalidCodePage, page)
	}
	displayType := q.mid
	if len(q.names) != 0 {
		if q.names[0] != nspiSMTPTemplateDN {
			return nspiWireError("GetTemplateInfo", nspiInvalidLocale, page)
		}
		displayType = 6
	}
	if displayType != 0 && displayType != 1 && displayType != 6 {
		return nspiWireError("GetTemplateInfo", nspiInvalidLocale, page)
	}
	var props []nspiTaggedValue
	if q.flags&1 != 0 {
		props = append(props, nspiTaggedValue{0x00010102, nspiBinary(nspiDisplayTemplate(displayType == 6, page, q.locale))})
	}
	if q.flags&4 != 0 {
		script := mapiWords(1, 0) // One instruction: halt.
		if displayType == 6 {
			script = mapiWords(3, 2, 0x3003001e, 0) // Emit the address, then halt.
		}
		props = append(props, nspiTaggedValue{0x00040102, nspiBinary(script)})
	}
	if q.flags&0x10 != 0 {
		addressType := "EX"
		if displayType == 6 {
			addressType = "SMTP"
		}
		props = append(props, nspiTaggedValue{0x3002001e, nspiString(addressType, 0x001e, page)})
	}
	return nspiAppendAux(nspiAppendTaggedValues(append(mapiWords(0, 0, page), 0xff), props))
}

// MS-OXOABKT sections 2.2.2.1.1–2.2.2.1.3. Strings follow the fixed rows,
// whose offsets are relative to the beginning of the table.
func nspiDisplayTemplate(editable bool, page, locale uint32) []byte {
	labels := [2]string{"Name", "Email"}
	if locale&0x3ff == 0x19 && page != 1252 {
		labels = [2]string{"Имя", "Почта"}
	}
	email := uint32(0x39fe001e)
	flags := uint32(0)
	if editable {
		email = 0x3003001e
		flags = 6 // Editable and required.
	}
	out := mapiWords(1, 4)
	var stringsData []byte
	const stringOffset = 8 + 4*36
	for i, tag := range []uint32{0x3001001e, email} {
		y := uint32(12 + i*25)
		out = append(out, mapiWords(8, 56, y, 17, 0, 0, 0, 0, uint32(stringOffset+len(stringsData)))...)
		stringsData = append(stringsData, mapiDirectoryString(labels[i], page)...)
		out = append(out, mapiWords(66, 129, y, 17, 1, flags, tag, 254, uint32(stringOffset+len(stringsData)))...)
		stringsData = append(stringsData, '*', 0)
	}
	return append(out, stringsData...)
}
