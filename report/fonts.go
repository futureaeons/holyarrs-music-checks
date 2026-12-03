package report

import (
	"embed"
	"encoding/base64"
	"strings"
	"sync"
)

// HolyArrs' own face, Geist (fontsource-variable/geist 5.3.0, the version
// app/frontend/package.json asks for at 1.3.17; SIL OFL 1.1, fonts/OFL.txt).
// The page can't load the app's files (an opaque frame, and every file a
// plugin serves it is blocked by Cross-Origin-Resource-Policy), but PageCSP
// allows font-src data:, so the Latin and Latin Extended subsets ride in
// the page itself (~60 KB as base64). Other scripts fall back to the
// system face, as they do in the app.
//
//go:embed fonts/geist-latin-wght.woff2 fonts/geist-latin-ext-wght.woff2
var fonts embed.FS

var fontCSS = sync.OnceValue(func() string {
	var b strings.Builder
	for _, f := range []struct{ file, ranges string }{
		{"fonts/geist-latin-ext-wght.woff2", "U+0100-02BA,U+02BD-02C5,U+02C7-02CC,U+02CE-02D7,U+02DD-02FF,U+0304,U+0308,U+0329,U+1D00-1DBF,U+1E00-1E9F,U+1EF2-1EFF,U+2020,U+20A0-20AB,U+20AD-20C0,U+2113,U+2C60-2C7F,U+A720-A7FF"},
		{"fonts/geist-latin-wght.woff2", "U+0000-00FF,U+0131,U+0152-0153,U+02BB-02BC,U+02C6,U+02DA,U+02DC,U+0304,U+0308,U+0329,U+2000-206F,U+20AC,U+2122,U+2191,U+2193,U+2212,U+2215,U+FEFF,U+FFFD"},
	} {
		data, err := fonts.ReadFile(f.file)
		if err != nil {
			continue // can't happen with go:embed; the system face stands in
		}
		b.WriteString(`@font-face{font-family:'Geist Variable';font-style:normal;font-display:swap;font-weight:100 900;src:url(data:font/woff2;base64,`)
		b.WriteString(base64.StdEncoding.EncodeToString(data))
		b.WriteString(`) format('woff2-variations');unicode-range:` + f.ranges + `}`)
	}
	return b.String()
})
