package storeindex

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

func formatUuidV4(b [16]byte) string {
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// NewTagId generates a random lowercase RFC 4122 UUIDv4 identifier for a public store tag.
func NewTagId() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return formatUuidV4(b)
}

// ValidTagId reports whether id is a valid lowercase canonical UUIDv4 string.
func ValidTagId(id string) bool {
	if len(id) != tagIdLen {
		return false
	}
	if id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return false
	}
	if id[14] != '4' {
		return false
	}
	switch id[19] {
	case '8', '9', 'a', 'b':
	default:
		return false
	}
	for i := range len(id) {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// DecodeYaml parses and validates a v1 index.yaml document.
// Unknown optional fields are ignored for forward compatibility within format version 1.
func DecodeYaml(raw []byte) (Index, error) {
	var idx Index
	if err := yaml.Unmarshal(raw, &idx); err != nil {
		return Index{}, fmt.Errorf("storeindex: decode yaml: %w", err)
	}
	if idx.Apps == nil {
		idx.Apps = []App{}
	}
	if bytes.Contains(raw, []byte("minimumOs")) {
		var legacy struct {
			Apps []struct {
				Versions []struct {
					MinimumOs string `yaml:"minimumOs"`
				} `yaml:"versions"`
			} `yaml:"apps"`
		}
		if err := yaml.Unmarshal(raw, &legacy); err == nil {
			for i := range idx.Apps {
				if i >= len(legacy.Apps) {
					break
				}
				for j := range idx.Apps[i].Versions {
					if j >= len(legacy.Apps[i].Versions) {
						break
					}
					if idx.Apps[i].Versions[j].MinOs == "" {
						idx.Apps[i].Versions[j].MinOs = legacy.Apps[i].Versions[j].MinimumOs
					}
				}
			}
		}
	}
	if err := Validate(idx); err != nil {
		return Index{}, err
	}
	return idx, nil
}

// Canonicalize sorts tags by name, sorts apps by bundleId, sorts each app's tags and versions,
// and normalizes tag/alias string slices deterministically.
func Canonicalize(idx *Index) {
	if idx == nil {
		return
	}
	if idx.Apps == nil {
		idx.Apps = []App{}
	}
	for i := range idx.Tags {
		idx.Tags[i].Name = strings.TrimSpace(idx.Tags[i].Name)
		idx.Tags[i].Aliases = uniqueNonEmpty(idx.Tags[i].Aliases)
	}
	slices.SortFunc(idx.Tags, func(a, b Tag) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Id, b.Id)
	})
	tagById := make(map[string]Tag, len(idx.Tags))
	for _, tag := range idx.Tags {
		tagById[tag.Id] = tag
	}

	slices.SortFunc(idx.Apps, func(a, b App) int {
		return strings.Compare(a.BundleId, b.BundleId)
	})
	for i := range idx.Apps {
		idx.Apps[i].Aliases = uniqueNonEmpty(idx.Apps[i].Aliases)
		idx.Apps[i].Tags = uniqueNonEmpty(idx.Apps[i].Tags)
		slices.SortFunc(idx.Apps[i].Tags, func(a, b string) int {
			ta, tb := tagById[a], tagById[b]
			if ta.Weight != tb.Weight {
				if tb.Weight > ta.Weight {
					return 1
				}
				return -1
			}
			if c := compareStringsFold(ta.Name, tb.Name); c != 0 {
				return c
			}
			return strings.Compare(a, b)
		})
		for j := range idx.Apps[i].Versions {
			if ra := idx.Apps[i].Versions[j].ReleasedAt; ra != "" {
				if parsed, err := time.Parse(time.RFC3339, ra); err == nil {
					idx.Apps[i].Versions[j].ReleasedAt = parsed.UTC().Format(time.RFC3339)
				}
			}
		}
		slices.SortFunc(idx.Apps[i].Versions, compareVersionsNewestFirst)
	}
}

// Validate verifies all invariants of a v1 store index.
func Validate(idx Index) error {
	if idx.Version != FormatVersion {
		return fmt.Errorf("storeindex: unsupported format version %d", idx.Version)
	}
	if strings.TrimSpace(idx.Store.Id) == "" || strings.TrimSpace(idx.Store.Name) == "" || !validHttpUrl(idx.Store.FilesUrl) {
		return errors.New("storeindex: store.id, store.name, and valid http(s) store.filesUrl are required")
	}
	if idx.Store.Homepage != "" && !validHttpUrl(idx.Store.Homepage) {
		return fmt.Errorf("storeindex: invalid store.homepage %q", idx.Store.Homepage)
	}
	if !validReleaseId(idx.ReleaseId) {
		return fmt.Errorf("storeindex: invalid releaseId %q", idx.ReleaseId)
	}
	if idx.Icons != nil {
		if err := validateAssetFile(*idx.Icons); err != nil {
			return fmt.Errorf("storeindex: icons: %w", err)
		}
	}

	tagSet := make(map[string]bool, len(idx.Tags))
	prevTag := ""
	for _, tag := range idx.Tags {
		if !ValidTagId(tag.Id) {
			return fmt.Errorf("storeindex: invalid tag id %q for %q", tag.Id, tag.Name)
		}
		if tagSet[tag.Id] {
			return fmt.Errorf("storeindex: duplicate tag id %q", tag.Id)
		}
		tagSet[tag.Id] = true
		if strings.TrimSpace(tag.Name) == "" {
			return errors.New("storeindex: tag name is required")
		}
		if prevTag != "" && tag.Name <= prevTag {
			return fmt.Errorf("storeindex: tags must be strictly sorted by unique name (got %q after %q)", tag.Name, prevTag)
		}
		prevTag = tag.Name
		if !validTagColorToken(tag.Color) {
			return fmt.Errorf("storeindex: invalid tag color %q for %q", tag.Color, tag.Name)
		}
		if err := validateAliasList(tag.Aliases, "tag "+tag.Name); err != nil {
			return err
		}
	}

	seenCdHashes := make(map[string]bool)
	seenPaths := make(map[string]bool)
	prevBid := ""
	for _, app := range idx.Apps {
		if app.BundleId == "" || app.Name == "" {
			return errors.New("storeindex: app bundleId and name are required")
		}
		if prevBid != "" && app.BundleId <= prevBid {
			return fmt.Errorf("storeindex: apps must be strictly sorted by unique bundleId (got %q after %q)", app.BundleId, prevBid)
		}
		prevBid = app.BundleId

		if app.Icon != "" && !ValidIconName(app.Icon) {
			return fmt.Errorf("storeindex: invalid icon filename %q for %s", app.Icon, app.BundleId)
		}
		seenAppTags := make(map[string]bool, len(app.Tags))
		for _, tid := range app.Tags {
			if !tagSet[tid] {
				return fmt.Errorf("storeindex: app %s references unknown tag id %q", app.BundleId, tid)
			}
			if seenAppTags[tid] {
				return fmt.Errorf("storeindex: app %s lists tag id %q twice", app.BundleId, tid)
			}
			seenAppTags[tid] = true
		}
		if err := validateAliasList(app.Aliases, "app "+app.BundleId); err != nil {
			return err
		}
		if len(app.Versions) == 0 {
			return fmt.Errorf("storeindex: app %s has no versions", app.BundleId)
		}
		for _, ver := range app.Versions {
			if ver.Version == "" || ver.Build == "" {
				return fmt.Errorf("storeindex: version and build are required for %s", app.BundleId)
			}
			if ver.ReleasedAt != "" {
				if _, err := time.Parse(time.RFC3339, ver.ReleasedAt); err != nil {
					return fmt.Errorf("storeindex: invalid releasedAt %q for %s", ver.ReleasedAt, app.BundleId)
				}
			}
			if !isLowerHex(ver.CdHash, cdHashHexLen) {
				return fmt.Errorf("storeindex: invalid cdHash %q for %s", ver.CdHash, app.BundleId)
			}
			if seenCdHashes[ver.CdHash] {
				return fmt.Errorf("storeindex: duplicate cdHash %s", ver.CdHash)
			}
			seenCdHashes[ver.CdHash] = true

			if err := validateAssetFile(ver.File); err != nil {
				return fmt.Errorf("storeindex: %s %s (%s): %w", app.BundleId, ver.Version, ver.Build, err)
			}
			if seenPaths[ver.File.Path] {
				return fmt.Errorf("storeindex: duplicate file path %q", ver.File.Path)
			}
			seenPaths[ver.File.Path] = true
		}
	}
	return nil
}

// EncodeYaml canonicalizes, validates, and serializes idx into deterministic UTF-8 YAML.
func EncodeYaml(idx Index) ([]byte, error) {
	Canonicalize(&idx)
	if err := Validate(idx); err != nil {
		return nil, err
	}

	root := yamlMapping()
	appendYamlUint(root, "version", idx.Version)
	appendYamlNode(root, "store", encodeStoreNode(idx.Store))
	appendYamlString(root, "releaseId", idx.ReleaseId)
	if idx.Icons != nil {
		appendYamlNode(root, "icons", encodeAssetNode(*idx.Icons))
	}
	if len(idx.Tags) > 0 {
		tagsSeq := yamlSequence(false)
		for _, tag := range idx.Tags {
			tagsSeq.Content = append(tagsSeq.Content, encodeTagNode(tag))
		}
		appendYamlNode(root, "tags", tagsSeq)
	}
	appsSeq := yamlSequence(len(idx.Apps) == 0)
	for _, app := range idx.Apps {
		appsSeq.Content = append(appsSeq.Content, encodeAppNode(app))
	}
	appendYamlNode(root, "apps", appsSeq)

	doc := &yaml.Node{
		Kind:    yaml.DocumentNode,
		Content: []*yaml.Node{root},
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		enc.Close()
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// BuildIndexZip serializes idx into index.yaml and packs it into a deterministic index.zip archive.
func BuildIndexZip(idx Index) (zipBytes []byte, yamlBytes []byte, err error) {
	yamlBytes, err = EncodeYaml(idx)
	if err != nil {
		return nil, nil, err
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestCompression)
	})
	hdr := &zip.FileHeader{
		Name:     IndexFilename,
		Method:   zip.Deflate,
		Modified: deterministicZipTime(),
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return nil, nil, err
	}
	if _, err := w.Write(yamlBytes); err != nil {
		return nil, nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), yamlBytes, nil
}

// ReadIndexZip extracts and validates index.yaml from an index.zip archive.
func ReadIndexZip(zipBytes []byte) (Index, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return Index{}, fmt.Errorf("storeindex: open index.zip: %w", err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != IndexFilename {
		return Index{}, fmt.Errorf("storeindex: index.zip must contain only %s", IndexFilename)
	}
	f := zr.File[0]
	if f.UncompressedSize64 > maxIndexYamlBytes {
		return Index{}, fmt.Errorf("storeindex: %s exceeds maximum allowed size", IndexFilename)
	}
	rc, err := f.Open()
	if err != nil {
		return Index{}, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxIndexYamlBytes+1))
	if err != nil {
		return Index{}, err
	}
	if len(raw) > maxIndexYamlBytes {
		return Index{}, fmt.Errorf("storeindex: %s exceeds maximum allowed size", IndexFilename)
	}
	return DecodeYaml(raw)
}

func deterministicZipTime() time.Time {
	return time.Date(deterministicYear, time.January, 1, 0, 0, 0, 0, time.UTC)
}

func encodeStoreNode(s StoreMeta) *yaml.Node {
	n := yamlMapping()
	appendYamlString(n, "id", s.Id)
	appendYamlString(n, "name", s.Name)
	if s.Description != "" {
		appendYamlString(n, "description", s.Description)
	}
	if s.Homepage != "" {
		appendYamlString(n, "homepage", s.Homepage)
	}
	appendYamlString(n, "filesUrl", s.FilesUrl)
	return n
}

func encodeAssetNode(a AssetFile) *yaml.Node {
	n := yamlMapping()
	appendYamlString(n, "path", a.Path)
	appendYamlUint(n, "size", a.Size)
	appendYamlString(n, "sha256", a.Sha256)
	return n
}

func encodeTagNode(tag Tag) *yaml.Node {
	n := yamlMapping()
	appendYamlString(n, "id", tag.Id)
	appendYamlString(n, "name", tag.Name)
	if tag.Color != "" {
		appendYamlString(n, "color", string(tag.Color))
	}
	if tag.Weight != 0 {
		appendYamlInt(n, "weight", tag.Weight)
	}
	if len(tag.Aliases) > 0 {
		aliases := yamlSequence(true)
		for _, alias := range tag.Aliases {
			aliases.Content = append(aliases.Content, quotedScalar(alias))
		}
		appendYamlNode(n, "aliases", aliases)
	}
	return n
}

func encodeAppNode(app App) *yaml.Node {
	n := yamlMapping()
	appendYamlString(n, "bundleId", app.BundleId)
	if app.AppId > 0 {
		appendYamlUint(n, "appId", app.AppId)
	}
	appendYamlString(n, "name", app.Name)
	if app.ArtistName != "" {
		appendYamlString(n, "artistName", app.ArtistName)
	}
	if app.ArtistId > 0 {
		appendYamlUint(n, "artistId", app.ArtistId)
	}
	if app.Icon != "" {
		appendYamlString(n, "icon", app.Icon)
	}
	if len(app.Tags) > 0 {
		tags := yamlSequence(true)
		for _, tid := range app.Tags {
			tags.Content = append(tags.Content, quotedScalar(tid))
		}
		appendYamlNode(n, "tags", tags)
	}
	if len(app.Aliases) > 0 {
		aliases := yamlSequence(true)
		for _, alias := range app.Aliases {
			aliases.Content = append(aliases.Content, quotedScalar(alias))
		}
		appendYamlNode(n, "aliases", aliases)
	}
	versions := yamlSequence(false)
	for _, v := range app.Versions {
		versions.Content = append(versions.Content, encodeVersionNode(v))
	}
	appendYamlNode(n, "versions", versions)
	return n
}

func encodeVersionNode(v Version) *yaml.Node {
	n := yamlMapping()
	appendYamlString(n, "version", v.Version)
	appendYamlString(n, "build", v.Build)
	if v.MinOs != "" {
		appendYamlString(n, "minOs", v.MinOs)
	}
	if v.ReleasedAt != "" {
		appendYamlString(n, "releasedAt", v.ReleasedAt)
	}
	appendYamlString(n, "cdHash", v.CdHash)
	appendYamlNode(n, "file", encodeAssetNode(v.File))
	return n
}

func yamlMapping() *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
}

func yamlSequence(flow bool) *yaml.Node {
	style := yaml.Style(0)
	if flow {
		style = yaml.FlowStyle
	}
	return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: style}
}

func quotedScalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: value}
}

func appendYamlNode(mapping *yaml.Node, key string, val *yaml.Node) {
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, val)
}

func appendYamlString(mapping *yaml.Node, key, value string) {
	appendYamlNode(mapping, key, quotedScalar(value))
}

func appendYamlUint(mapping *yaml.Node, key string, value uint64) {
	appendYamlNode(mapping, key, &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!int",
		Value: strconv.FormatUint(value, 10),
	})
}

func appendYamlInt(mapping *yaml.Node, key string, value int) {
	appendYamlNode(mapping, key, &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!int",
		Value: strconv.Itoa(value),
	})
}

func compareVersionsNewestFirst(a, b Version) int {
	if c := compareNatural(b.Version, a.Version); c != 0 {
		return c
	}
	if c := compareNatural(b.Build, a.Build); c != 0 {
		return c
	}
	if c := strings.Compare(a.CdHash, b.CdHash); c != 0 {
		return c
	}
	return strings.Compare(a.File.Sha256, b.File.Sha256)
}

func compareNatural(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da := isAsciiDigit(a[ia])
		db := isAsciiDigit(b[ib])
		if da && db {
			ea, eb := ia, ib
			for ea < len(a) && isAsciiDigit(a[ea]) {
				ea++
			}
			for eb < len(b) && isAsciiDigit(b[eb]) {
				eb++
			}
			sa := strings.TrimLeft(a[ia:ea], "0")
			sb := strings.TrimLeft(b[ib:eb], "0")
			if len(sa) != len(sb) {
				if len(sa) < len(sb) {
					return -1
				}
				return 1
			}
			if c := strings.Compare(sa, sb); c != 0 {
				return c
			}
			if ea-ia != eb-ib {
				if ea-ia < eb-ib {
					return -1
				}
				return 1
			}
			ia, ib = ea, eb
			continue
		}
		if da != db {
			if !da {
				return -1
			}
			return 1
		}
		if a[ia] != b[ib] {
			if a[ia] < b[ib] {
				return -1
			}
			return 1
		}
		ia++
		ib++
	}
	switch {
	case ia < len(a):
		return 1
	case ib < len(b):
		return -1
	default:
		return 0
	}
}

func isAsciiDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func validHttpUrl(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.Fragment == ""
}

func hasUnsafePathByte(s string, extra string) bool {
	if strings.ContainsAny(s, extra) {
		return true
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func validReleaseId(id string) bool {
	if id == "" || id == "." || id == ".." || hasUnsafePathByte(id, "/\\ ?#% \t\r\n") {
		return false
	}
	return true
}

func validateAssetFile(file AssetFile) error {
	if !validAssetPath(file.Path) {
		return fmt.Errorf("invalid asset path %q", file.Path)
	}
	if file.Size == 0 || file.Size > math.MaxInt64 {
		return fmt.Errorf("asset %q size out of range", file.Path)
	}
	if !isLowerHex(file.Sha256, sha256HexLen) {
		return fmt.Errorf("invalid sha256 %q for %q", file.Sha256, file.Path)
	}
	return nil
}

func validAssetPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) != 2 {
		return false
	}
	releaseId, fileName := parts[0], parts[1]
	if !validReleaseId(releaseId) || fileName == "" || fileName == "." || fileName == ".." {
		return false
	}
	return !hasUnsafePathByte(fileName, "\\ ?#% \t\r\n")
}

func isLowerHex(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func validTagColorToken(color TagColor) bool {
	if color == "" {
		return true
	}
	if len(color) > maxTagColorLen {
		return false
	}
	for i := range len(color) {
		c := color[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func validateAliasList(aliases []string, owner string) error {
	for _, alias := range aliases {
		if strings.TrimSpace(alias) == "" {
			return fmt.Errorf("storeindex: %s has empty alias", owner)
		}
	}
	return nil
}
