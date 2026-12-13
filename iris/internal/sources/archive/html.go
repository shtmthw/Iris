package archive

import "github.com/shtmthw/Iris/iris/internal/textx"

func htmlText(s string) string { return textx.StripHTML(s) }
