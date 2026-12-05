package db

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	catalogSearch searchSource = "catalog"
	packageSearch searchSource = "packages"
	shareSearch   searchSource = "shares"
)

type searchSource string

func fold(value string) string { return strings.ToLower(value) }

func isSearchWord(value string) bool {
	for _, r := range value {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return value != ""
}

// Queries of three or more runes use the trigram index; two-rune word queries use the unicode61 prefix index.
func searchIds(source searchSource, query string) (string, []any) {
	query = fold(query)
	if utf8.RuneCountInString(query) == 2 {
		if !isSearchWord(query) {
			return "SELECT d.entity_id FROM search_documents d WHERE 0 AND d.source=?", []any{source}
		}
		return `SELECT d.entity_id FROM search_words
 CROSS JOIN search_documents d ON d.id=search_words.rowid WHERE d.source=? AND search_words MATCH ?`, []any{source, `"` + query + `"*`}
	}
	// CROSS JOIN keeps FTS hits ahead of metadata lookups by primary key.
	return `SELECT d.entity_id FROM search_names
 CROSS JOIN search_documents d ON d.id=search_names.rowid WHERE d.source=? AND search_names MATCH ?`, []any{source, `"` + strings.ReplaceAll(query, `"`, `""`) + `"`}
}

func searchFilter(source searchSource, where string, args []any, query string) (string, []any) {
	if query == "" {
		return where, args
	}
	ids, values := searchIds(source, query)
	return where + " AND id IN (" + ids + ")", append(args, values...)
}
