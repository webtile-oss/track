package cli

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	// hookMaxStreamBytes bounds the total JSON read from hook stdin so multi-megabyte Claude Edit/Bash payloads
	// are decoded completely without mid-JSON truncation while still protecting against unbounded input.
	hookMaxStreamBytes = 32 << 20
	// hookMaxStringBytes caps retained diagnostic strings (stdout, stderr, output, result) by keeping the head
	// and tail (32 KiB each) on valid UTF-8 boundaries.
	hookMaxStringBytes = 64 << 10
	// hookMaxPatchBytes bounds patch strings (Codex apply_patch) before scanning *** File headers.
	hookMaxPatchBytes = 256 << 10
	// hookMaxDepth and hookMaxArrayItems bound nested JSON structures during streaming decode.
	hookMaxDepth      = 16
	hookMaxArrayItems = 256
	hookMaxObjectKeys = 256
)

// skipHookBlobKeys names large non-diagnostic content fields (such as Claude Edit's originalFile or structuredPatch)
// that carry neither command output nor file paths and are skipped directly on the JSON stream.
var skipHookBlobKeys = map[string]struct{}{
	"originalFile":    {},
	"original_file":   {},
	"new_string":      {},
	"old_string":      {},
	"newString":       {},
	"oldString":       {},
	"new_source":      {},
	"newSource":       {},
	"oldText":         {},
	"newText":         {},
	"structuredPatch": {},
	"diff":            {},
}

// readHookPayloadObject streams one JSON object from r (capped at hookMaxStreamBytes), skipping large edit-content
// blobs and head+tail slicing large strings to 64 KiB so payloads over 1 MiB never truncate mid-JSON. A nil reader
// or interactive terminal returns (nil, false, nil) without blocking.
func readHookPayloadObject(r io.Reader) (map[string]any, bool, error) {
	if r == nil {
		return nil, false, nil
	}
	if f, ok := r.(*os.File); ok {
		if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return nil, false, nil
		}
	}
	dec := json.NewDecoder(io.LimitReader(r, hookMaxStreamBytes))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, false, nil
		}
		return nil, false, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, false, nil
	}
	obj, err := readBoundedObject(dec, 0)
	if err != nil {
		return nil, false, err
	}
	return obj, true, nil
}

func readBoundedObject(dec *json.Decoder, depth int) (map[string]any, error) {
	out := make(map[string]any)
	count := 0
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, &json.SyntaxError{}
		}
		if _, skip := skipHookBlobKeys[key]; skip || depth >= hookMaxDepth || count >= hookMaxObjectKeys {
			if err := skipStreamValue(dec); err != nil {
				return nil, err
			}
			continue
		}
		val, err := readBoundedValue(dec, key, depth+1)
		if err != nil {
			return nil, err
		}
		out[key] = val
		count++
	}
	if _, err := dec.Token(); err != nil { // consume '}'
		return nil, err
	}
	return out, nil
}

func readBoundedArray(dec *json.Decoder, parentKey string, depth int) ([]any, error) {
	var out []any
	count := 0
	for dec.More() {
		if depth >= hookMaxDepth || count >= hookMaxArrayItems {
			if err := skipStreamValue(dec); err != nil {
				return nil, err
			}
			continue
		}
		val, err := readBoundedValue(dec, parentKey, depth+1)
		if err != nil {
			return nil, err
		}
		out = append(out, val)
		count++
	}
	if _, err := dec.Token(); err != nil { // consume ']'
		return nil, err
	}
	return out, nil
}

func readBoundedValue(dec *json.Decoder, key string, depth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			return readBoundedObject(dec, depth)
		case '[':
			return readBoundedArray(dec, key, depth)
		default:
			return nil, &json.SyntaxError{}
		}
	case string:
		return boundHookString(key, v), nil
	default:
		return v, nil
	}
}

func skipStreamValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || (delim != '{' && delim != '[') {
		return nil
	}
	depth := 1
	for depth > 0 {
		next, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := next.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

// boundHookString keeps large diagnostic strings bounded to hookMaxStringBytes via UTF-8-safe head+tail slicing.
// For Codex apply_patch strings that exceed the cap, the *** File header lines are preserved so edited files are
// never lost even in huge patches.
func boundHookString(key, s string) string {
	if len(s) <= hookMaxStringBytes {
		return s
	}
	if strings.Contains(s, "*** Begin Patch") && len(s) <= hookMaxPatchBytes {
		return s
	}
	if strings.Contains(s, "*** Begin Patch") {
		var headers []string
		headers = append(headers, "*** Begin Patch")
		for line := range strings.SplitSeq(s, "\n") {
			trimmed := strings.TrimSpace(line)
			for _, prefix := range hookPatchHeaders {
				if strings.HasPrefix(trimmed, prefix) {
					headers = append(headers, trimmed)
					break
				}
			}
		}
		return strings.Join(headers, "\n")
	}
	_ = key
	half := hookMaxStringBytes / 2
	headEnd := half
	for headEnd > 0 && !utf8.RuneStart(s[headEnd]) {
		headEnd--
	}
	tailStart := len(s) - half
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	return s[:headEnd] + "\n...\n" + s[tailStart:]
}
