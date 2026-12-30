package applekit

import (
	"crypto/sha256"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxDeviceNameRunes = 64
)

const (
	machineNameSuffix = "eseum"
)

var machineNamePrefixes = [64]string{
	"Th", "El", "Od", "Per", "Orph", "Morph", "Prot", "Ner",
	"Herm", "Athen", "Apoll", "Hel", "Selen", "Hest", "Artem", "Prometh",
	"Achill", "Aen", "Icar", "Cadm", "Nest", "Cli", "Thal", "Calli",
	"Aur", "Sol", "Lun", "Cael", "Aether", "Terr", "Mar", "Silv",
	"Flor", "Bor", "Zephyr", "Vesper", "Auror", "Orion", "Lyr", "Cygn",
	"Arct", "Sir", "Antar", "Veg", "Rigel", "Altair", "Pegas", "Arcad",
	"Delph", "Olymp", "Rhod", "Aeg", "Ion", "Thul", "Tiber", "Corinth",
	"Valer", "Cass", "Luc", "Marc", "Jul", "Flav", "Octav", "Astr",
}

func deviceMachineName(uuid [16]byte) string {
	digest := sha256.Sum256(uuid[:])
	prefix := machineNamePrefixes[digest[0]%uint8(len(machineNamePrefixes))]
	return prefix + machineNameSuffix
}

// ValidDeviceName reports whether name is empty (meaning default) or a trimmed,
// valid UTF-8 device name without control characters within MaxDeviceNameRunes.
func ValidDeviceName(name string) bool {
	if name == "" {
		return true
	}
	return utf8.ValidString(name) &&
		name == strings.TrimSpace(name) &&
		utf8.RuneCountInString(name) <= MaxDeviceNameRunes &&
		!strings.ContainsFunc(name, unicode.IsControl)
}
