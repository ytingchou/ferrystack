package main

// Parsing for the Win32 GetOpenFileNameW multi-select result buffer.
// Platform-independent so it is unit-tested on Linux.
//
// Buffer format (OFN_ALLOWMULTISELECT | OFN_EXPLORER):
//   - single selection: "C:\dir\file.txt\0\0"
//   - multi selection:  "C:\dir\0file1.txt\0file2.txt\0\0"
//     (directory first, then bare file names, NUL-separated)

import "strings"

func parseOpenFileNameBuffer(buf []uint16) []string {
	var parts []string
	start := 0
	for i, c := range buf {
		if c != 0 {
			continue
		}
		if i == start {
			break // empty segment = end of list (double NUL)
		}
		parts = append(parts, utf16Decode(buf[start:i]))
		start = i + 1
	}
	if len(parts) == 0 {
		return nil
	}
	if len(parts) == 1 {
		return parts // single selection is already a full path
	}
	dir := parts[0]
	sep := `\`
	if strings.HasSuffix(dir, `\`) || strings.HasSuffix(dir, "/") {
		sep = ""
	}
	out := make([]string, 0, len(parts)-1)
	for _, name := range parts[1:] {
		if name == "" {
			continue
		}
		out = append(out, dir+sep+name)
	}
	return out
}

// utf16Decode decodes UTF-16 code units (with surrogate pairs) to a string.
// Kept dependency-free so pickparse.go stays platform-independent.
func utf16Decode(u []uint16) string {
	var b strings.Builder
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c >= 0xD800 && c <= 0xDBFF && i+1 < len(u) {
			lo := u[i+1]
			if lo >= 0xDC00 && lo <= 0xDFFF {
				b.WriteRune(rune(0x10000 + (uint32(c-0xD800) << 10) + uint32(lo-0xDC00)))
				i++
				continue
			}
		}
		b.WriteRune(rune(c))
	}
	return b.String()
}
