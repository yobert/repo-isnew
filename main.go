package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"debug/elf"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
	"lukechampine.com/blake3"
)

const (
	exitSame      = 0
	exitError     = 1
	exitDifferent = 2
)

var buildInfoSkip = []string{
	"pkgver = ",
	"pkgbuild_sha256sum = ",
	"builddate = ",
	"builddir = ",
	"startdir = ",
}

var pkgInfoSkip = []string{
	"pkgver = ",
	"builddate = ",
	"size = ",
}

var elfSkipSections = map[string]bool{
	".note.go.buildid":   true,
	".go.buildinfo":      true,
	".note.gnu.build-id": true,
	".comment":           true,
	".debug_info":        true,
	".debug_abbrev":      true,
	".debug_line":        true,
	".debug_str":         true,
	".debug_ranges":      true,
	".debug_loc":         true,
	".debug_frame":       true,
	".debug_aranges":     true,
	".debug_pubnames":    true,
	".debug_pubtypes":    true,
	".zdebug_info":       true,
	".zdebug_abbrev":     true,
	".zdebug_line":       true,
	".zdebug_str":        true,
	".zdebug_ranges":     true,
	".zdebug_loc":        true,
	".zdebug_frame":      true,
	".gopclntab":         true,
}

var elfMagic = []byte{0x7f, 'E', 'L', 'F'}

var goBuildVCSPatterns = []*regexp.Regexp{
	regexp.MustCompile(`build\tvcs\.revision=[^\n]+`),
	regexp.MustCompile(`build\tvcs\.time=[^\n]+`),
	regexp.MustCompile(`build\tvcs\.modified=[^\n]+`),
}

func main() {
	os.Exit(run())
}

func run() int {
	if len(os.Args) != 4 {
		fmt.Fprintf(os.Stderr, "Usage: %s <database.db.tar.zst> <pkgname> <new-package.pkg.tar.zst>\n", os.Args[0])
		return exitError
	}

	dbPath := os.Args[1]
	pkgName := os.Args[2]
	newPkgPath := os.Args[3]

	oldPkgPath, err := findOldPackage(dbPath, pkgName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error finding old package: %v\n", err)
		return exitError
	}

	if oldPkgPath == "" {
		fmt.Fprintf(os.Stderr, "package %q not found in database\n", pkgName)
		return exitError
	}

	same, err := comparePackages(oldPkgPath, newPkgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error comparing packages: %v\n", err)
		return exitError
	}

	if same {
		return exitSame
	}
	return exitDifferent
}

func findOldPackage(dbPath, pkgName string) (string, error) {
	f, err := os.Open(dbPath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	tr, err := newTarReader(dbPath, f)
	if err != nil {
		return "", err
	}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}

		parts := strings.Split(hdr.Name, "/")
		if len(parts) < 2 || parts[1] != "desc" {
			continue
		}

		dirName := parts[0]
		idx := strings.LastIndex(dirName, "-")
		if idx == -1 {
			continue
		}
		idx = strings.LastIndex(dirName[:idx], "-")
		if idx == -1 {
			continue
		}
		name := dirName[:idx]

		if name != pkgName {
			continue
		}

		content, err := io.ReadAll(tr)
		if err != nil {
			return "", err
		}

		filename := parseDescFilename(string(content))
		if filename == "" {
			return "", fmt.Errorf("no FILENAME in desc for %s", dirName)
		}

		dbDir := filepath.Dir(dbPath)
		return filepath.Join(dbDir, filename), nil
	}

	return "", nil
}

func parseDescFilename(content string) string {
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if line == "%FILENAME%" && i+1 < len(lines) {
			return lines[i+1]
		}
	}
	return ""
}

func newTarReader(path string, r io.Reader) (*tar.Reader, error) {
	var dr io.Reader
	var err error

	switch {
	case strings.HasSuffix(path, ".zst"):
		dr, err = zstd.NewReader(r)
		if err != nil {
			return nil, err
		}
	case strings.HasSuffix(path, ".gz"):
		dr, err = gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
	case strings.HasSuffix(path, ".xz"):
		return nil, fmt.Errorf("xz compression not supported")
	default:
		dr = r
	}

	return tar.NewReader(dr), nil
}

type fileEntry struct {
	name    string
	size    int64
	content []byte
}

func comparePackages(oldPath, newPath string) (bool, error) {
	oldFiles, err := readPackageFiles(oldPath)
	if err != nil {
		return false, fmt.Errorf("reading old package: %w", err)
	}

	newFiles, err := readPackageFiles(newPath)
	if err != nil {
		return false, fmt.Errorf("reading new package: %w", err)
	}

	same := true

	oldNames := make(map[string]bool)
	for name := range oldFiles {
		oldNames[name] = true
	}
	newNames := make(map[string]bool)
	for name := range newFiles {
		newNames[name] = true
	}

	var allNames []string
	for name := range oldNames {
		allNames = append(allNames, name)
	}
	for name := range newNames {
		if !oldNames[name] {
			allNames = append(allNames, name)
		}
	}
	sort.Strings(allNames)

	for _, name := range allNames {
		if name == ".MTREE" {
			continue
		}

		oldEntry, oldOk := oldFiles[name]
		newEntry, newOk := newFiles[name]

		if !oldOk {
			fmt.Printf("+ %s\n", name)
			same = false
			continue
		}
		if !newOk {
			fmt.Printf("- %s\n", name)
			same = false
			continue
		}

		if name == ".BUILDINFO" {
			if !compareFilteredFile(name, oldEntry.content, newEntry.content, buildInfoSkip) {
				same = false
			}
			continue
		}

		if name == ".PKGINFO" {
			if !compareFilteredFile(name, oldEntry.content, newEntry.content, pkgInfoSkip) {
				same = false
			}
			continue
		}

		oldData := maybeDecompress(name, oldEntry.content)
		newData := maybeDecompress(name, newEntry.content)
		if !compareContent(name, oldData, newData) {
			same = false
		}
	}

	return same, nil
}

func readPackageFiles(path string) (map[string]*fileEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	tr, err := newTarReader(path, f)
	if err != nil {
		return nil, err
	}

	files := make(map[string]*fileEntry)

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		if hdr.Typeflag != tar.TypeReg {
			continue
		}

		content, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}

		files[hdr.Name] = &fileEntry{
			name:    hdr.Name,
			size:    hdr.Size,
			content: content,
		}
	}

	return files, nil
}

func compareFilteredFile(name string, oldContent, newContent []byte, skipPrefixes []string) bool {
	oldLines := filterLines(oldContent, skipPrefixes)
	newLines := filterLines(newContent, skipPrefixes)

	if len(oldLines) != len(newLines) {
		fmt.Printf("! %s (line count differs)\n", name)
		return false
	}

	same := true
	for i := range oldLines {
		if oldLines[i] != newLines[i] {
			if same {
				fmt.Printf("! %s\n", name)
				same = false
			}
			fmt.Printf("  old line %d: %s\n", i+1, oldLines[i])
			fmt.Printf("  new line %d: %s\n", i+1, newLines[i])
		}
	}

	return same
}

func maybeDecompress(name string, content []byte) []byte {
	if !strings.HasSuffix(name, ".gz") {
		return content
	}
	gr, err := gzip.NewReader(bytes.NewReader(content))
	if err != nil {
		return content
	}
	defer gr.Close()
	decompressed, err := io.ReadAll(gr)
	if err != nil {
		return content
	}
	return decompressed
}

func compareContent(name string, oldData, newData []byte) bool {
	if isELF(oldData) && isELF(newData) {
		oldHash, err1 := hashELF(oldData)
		newHash, err2 := hashELF(newData)
		if err1 == nil && err2 == nil {
			if oldHash != newHash {
				fmt.Printf("! %s\n", name)
				return false
			}
			return true
		}
	}

	oldHash := blake3.Sum256(oldData)
	newHash := blake3.Sum256(newData)
	if oldHash != newHash {
		fmt.Printf("! %s\n", name)
		return false
	}
	return true
}

func isELF(data []byte) bool {
	return len(data) >= 4 && bytes.Equal(data[:4], elfMagic)
}

func hashELF(data []byte) ([32]byte, error) {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return [32]byte{}, err
	}
	defer f.Close()

	h := blake3.New(32, nil)

	for _, sec := range f.Sections {
		if sec == nil {
			continue
		}
		if elfSkipSections[sec.Name] || strings.HasPrefix(sec.Name, ".note.") {
			continue
		}
		if sec.Type == elf.SHT_NOBITS {
			continue
		}
		secData, err := sec.Data()
		if err != nil {
			continue
		}
		if sec.Name == ".rodata" {
			secData = maskGoBuildVCS(secData)
		}
		h.Write([]byte(sec.Name))
		h.Write(secData)
	}

	var out [32]byte
	h.Sum(out[:0])
	return out, nil
}

func maskGoBuildVCS(data []byte) []byte {
	result := make([]byte, len(data))
	copy(result, data)
	for _, re := range goBuildVCSPatterns {
		result = re.ReplaceAll(result, []byte{})
	}
	return result
}

func filterLines(content []byte, skipPrefixes []string) []string {
	var result []string
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		line := scanner.Text()
		skip := false
		for _, prefix := range skipPrefixes {
			if strings.HasPrefix(line, prefix) {
				skip = true
				break
			}
		}
		if !skip {
			result = append(result, line)
		}
	}
	return result
}
