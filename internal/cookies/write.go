package cookies

import (
	"fmt"
	"io"
	"strconv"
	"strings"
)

// fileHeader marks the output as a Netscape cookie file. yt-dlp refuses a
// cookies file whose first line is not this exact comment.
const fileHeader = "# Netscape HTTP Cookie File"

// Write emits the jar in Netscape cookies.txt format, the layout Parse reads
// and yt-dlp consumes. HttpOnly state is not tracked by Jar, so every cookie is
// written as a plain row; yt-dlp treats the two forms identically.
func Write(w io.Writer, jar Jar) error {
	if _, err := fmt.Fprintln(w, fileHeader); err != nil {
		return fmt.Errorf("cookies: writing header: %w", err)
	}
	for _, cookie := range jar {
		if _, err := fmt.Fprintln(w, formatLine(cookie)); err != nil {
			return fmt.Errorf("cookies: writing cookie %q: %w", cookie.Name, err)
		}
	}
	return nil
}

// formatLine renders one cookie as a tab-separated Netscape row. The
// includeSubdomains flag mirrors the Netscape convention: true exactly when the
// domain is written with a leading dot.
func formatLine(cookie Cookie) string {
	expiry := int64(0)
	if !cookie.IsSession() {
		expiry = cookie.Expires.Unix()
	}
	return strings.Join([]string{
		cookie.Domain,
		formatFlag(strings.HasPrefix(cookie.Domain, ".")),
		cookie.Path,
		formatFlag(cookie.Secure),
		strconv.FormatInt(expiry, 10),
		cookie.Name,
		cookie.Value,
	}, "\t")
}

// formatFlag renders a boolean in the upper-case form the Netscape format uses.
func formatFlag(value bool) string {
	if value {
		return "TRUE"
	}
	return "FALSE"
}
