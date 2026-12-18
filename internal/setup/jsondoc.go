package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/webtile-oss/track/internal/brand"
)

// maxJSONDocBytes caps how many bytes setup reads from one JSON configuration file.
const maxJSONDocBytes = 4 << 20

// jsonBackupLayout formats the UTC timestamp in backup filenames.
const jsonBackupLayout = "20060102T150405Z"

// jsonDocMode restricts new configuration files to the owner, since harness settings can hold tokens.
const jsonDocMode fs.FileMode = 0o600

// utf8BOM is stripped before decoding JSON written by editors that emit a byte order mark.
var utf8BOM = []byte("\xef\xbb\xbf")

// jsonDoc is one JSON object configuration file that setup edits in place. It keeps every key that setup
// does not own and backs up the original bytes before replacing the file.
type jsonDoc struct {
	path   string
	raw    []byte
	exists bool
	mode   fs.FileMode
	doc    map[string]any
}

// resolveConfigPath follows a symlink at path to its target so setup edits the target and keeps the link.
// A dangling link is an error.
func resolveConfigPath(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return path, nil
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%s is a symlink that cannot be followed (%w); fix the link, setup changed nothing", path, err)
	}
	return target, nil
}

// loadJSONDoc reads the JSON object at path, following a valid symlink. A missing file loads as an empty
// document. Invalid JSON, a non-regular file, or an oversized file fails without changing anything.
func loadJSONDoc(path string) (jsonDoc, error) {
	target, err := resolveConfigPath(path)
	if err != nil {
		return jsonDoc{}, err
	}
	file := jsonDoc{path: target, mode: jsonDocMode}
	info, err := os.Stat(target)
	if errors.Is(err, fs.ErrNotExist) {
		file.doc = map[string]any{}
		return file, nil
	}
	if err != nil {
		return jsonDoc{}, err
	}
	if !info.Mode().IsRegular() {
		return jsonDoc{}, fmt.Errorf("%s is not a regular file; setup changed nothing", target)
	}
	raw, err := readLimitedFile(target, maxJSONDocBytes)
	if err != nil {
		return jsonDoc{}, err
	}
	doc, err := decodeJSONObject(raw)
	if err != nil {
		return jsonDoc{}, fmt.Errorf("%s is not a JSON object (%w); fix or remove it, setup changed nothing", target, err)
	}
	file.raw = raw
	file.exists = true
	file.mode = info.Mode().Perm()
	file.doc = doc
	return file, nil
}

// readLimitedFile returns the content of path and fails when it holds more than limit bytes.
func readLimitedFile(path string, limit int64) ([]byte, error) {
	fh, err := os.Open(path) //nolint:gosec // G304: path is a configuration file in the user's home directory, resolved by resolveConfigPath.
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	raw, err := io.ReadAll(io.LimitReader(fh, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes; setup changed nothing", path, limit)
	}
	return raw, nil
}

// decodeJSONObject parses one JSON object, keeping numbers as json.Number so unrelated values round-trip
// unchanged. Empty or whitespace-only input parses as an empty object.
func decodeJSONObject(raw []byte) (map[string]any, error) {
	data := bytes.TrimPrefix(raw, utf8BOM)
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data follows the JSON object")
	}
	if doc == nil {
		return nil, errors.New("the value is null")
	}
	return doc, nil
}

// encodeJSONObject formats doc as 2-space indented JSON with a trailing newline and unescaped HTML.
func encodeJSONObject(doc map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// cloneDoc returns an independent copy of doc, so edits never alias the loaded document.
func cloneDoc(doc map[string]any) (map[string]any, error) {
	data, err := encodeJSONObject(doc)
	if err != nil {
		return nil, err
	}
	return decodeJSONObject(data)
}

// jsonObjectField returns doc[key] as an object, or an empty object when the key is absent. Any other shape
// is an error so setup never overwrites a value it does not understand.
func jsonObjectField(doc map[string]any, key string) (map[string]any, error) {
	raw, ok := doc[key]
	if !ok {
		return map[string]any{}, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a JSON object; setup changed nothing", key)
	}
	return obj, nil
}

// save writes f atomically. ownedOnly reports that the file held only entries that setup owns, so nothing of the
// user's is at risk and no backup is written. When f is then an empty object, the file is deleted rather than left as
// {}. For any other existing file, save first writes an exclusive backup and returns its path, or "" when the file was
// new.
func (f jsonDoc) save(now time.Time, ownedOnly bool) (string, error) {
	if ownedOnly && f.exists && len(f.doc) == 0 {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return "", nil
	}
	data, err := encodeJSONObject(f.doc)
	if err != nil {
		return "", err
	}
	backup := ""
	if f.exists && !ownedOnly {
		backup, err = writeBackupFile(jsonBackupPath(f.path, now), f.raw)
		if err != nil {
			return "", fmt.Errorf("backup %s: %w", f.path, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return backup, err
	}
	if err := replaceFile(f.path, data, f.mode); err != nil {
		return backup, err
	}
	return backup, nil
}

// onlySetupContent reports whether the configuration document doc holds nothing that setup did not write, so that
// saving over it needs no backup. That is the case when doc is empty, or when removing setup's entries leaves it empty
// (withoutOwned) and writing the entries of this setup run into it changes nothing (withSetup). An owned entry that
// differs from what this setup run writes, for example one whose timeout or matcher the user changed, one with a key
// the user added, or one that an older version wrote, keeps the backup, because the write would lose that content.
func onlySetupContent(doc, withoutOwned, withSetup map[string]any) bool {
	if isEmptyContainer(doc) {
		return true
	}
	return isEmptyContainer(withoutOwned) && reflect.DeepEqual(doc, withSetup)
}

// isEmptyContainer reports whether v holds no value of its own: an empty object or array, or one whose members are all
// empty containers. Such a value is what removing setup's entries leaves behind.
func isEmptyContainer(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for _, child := range t {
			if !isEmptyContainer(child) {
				return false
			}
		}
		return true
	case []any:
		for _, child := range t {
			if !isEmptyContainer(child) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// jsonBackupPath returns the backup filename written beside path before modifying it.
func jsonBackupPath(path string, now time.Time) string {
	return path + "." + brand.BinaryName + "-backup-" + now.UTC().Format(jsonBackupLayout)
}

// writeBackupFile creates a backup copy of data exclusively with 0600 permissions, so an existing backup is
// never overwritten and secrets are not copied with looser modes. When the name is taken it appends a counter.
// It returns the path it created.
func writeBackupFile(base string, data []byte) (string, error) {
	for i := range 100 {
		path := base
		if i > 0 {
			path = fmt.Sprintf("%s-%d", base, i+1)
		}
		fh, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: exclusive backup beside the user's own configuration file.
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = fh.Write(data)
		if closeErr := fh.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("no free backup name beside %s", base)
}

// replaceFile atomically replaces path via a temporary file in the same directory.
func replaceFile(path string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"."+brand.BinaryName+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(perm)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmpName, path)
	}
	if err != nil {
		_ = os.Remove(tmpName)
	}
	return err
}
