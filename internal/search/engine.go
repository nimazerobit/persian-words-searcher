package search

import (
	"database/sql"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	CategoryAll     = "همه"
	CategoryInsults = "فحش ها"
)

// Categories preserves the exact display order used by the UI.
var Categories = []string{
	CategoryAll,
	CategoryInsults,
	"اسم دختر",
	"اسم پسر",
	"شغل ها",
	"رنگ ها",
	"اسم ماشین",
	"اسم حیوانات",
	"آمیرزا",
}

type CharCount struct {
	Idx uint8
	Cnt uint8
}

// WordEntry is a 32-byte cache-friendly representation of a word.
type WordEntry struct {
	Word      string
	Mask      uint64
	CountsOff uint32
	CountsLen uint8
	RuneLen   uint8
}

type Engine struct {
	allNonInsult []WordEntry
	byCategory   map[string][]WordEntry
	countsArena  []CharCount
	charToIdx    map[rune]uint8
	asciiIdx     [128]uint8 // fast lookup for ASCII runes; 255 = unmapped
	persianIdx   [256]uint8 // fast lookup for U+0600..U+06FF; 255 = unmapped
}

type ValidationError struct {
	Message string
	Fields  []string
}

func normalizeRune(r rune) rune {
	switch r {
	case 'آ', 'أ':
		return 'ا'
	case 'ي':
		return 'ی'
	default:
		return r
	}
}

// LoadFromSQLite loads all words from the SQLite database into compact,
// length-sorted in-memory slices and closes the database immediately.
func LoadFromSQLite(dbPath string) (*Engine, error) {
	db, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query("SELECT word, category FROM words ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rawRow struct {
		word     string
		category string
	}
	var raw []rawRow
	runeFreq := make(map[rune]int, 96)

	for rows.Next() {
		var w, c string
		if err := rows.Scan(&w, &c); err != nil {
			return nil, err
		}
		raw = append(raw, rawRow{word: w, category: c})
		for _, r := range w {
			runeFreq[normalizeRune(r)]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Assign lower indices (0..62) to the most frequent runes so the 64-bit
	// bitmask prefilter has maximum selectivity.
	type rf struct {
		r    rune
		freq int
	}
	sortedRunes := make([]rf, 0, len(runeFreq))
	for r, f := range runeFreq {
		sortedRunes = append(sortedRunes, rf{r: r, freq: f})
	}
	sort.Slice(sortedRunes, func(i, j int) bool {
		if sortedRunes[i].freq != sortedRunes[j].freq {
			return sortedRunes[i].freq > sortedRunes[j].freq
		}
		return sortedRunes[i].r < sortedRunes[j].r
	})

	eng := &Engine{
		byCategory: make(map[string][]WordEntry, len(Categories)),
		charToIdx:  make(map[rune]uint8, len(sortedRunes)),
	}
	for i := range eng.asciiIdx {
		eng.asciiIdx[i] = 255
	}
	for i := range eng.persianIdx {
		eng.persianIdx[i] = 255
	}

	for i, item := range sortedRunes {
		if i >= 254 {
			break
		}
		idx := uint8(i)
		eng.charToIdx[item.r] = idx
		if item.r >= 0 && item.r < 128 {
			eng.asciiIdx[item.r] = idx
		} else if item.r >= 0x0600 && item.r <= 0x06FF {
			eng.persianIdx[item.r-0x0600] = idx
		}
	}

	eng.allNonInsult = make([]WordEntry, 0, len(raw))
	eng.countsArena = make([]CharCount, 0, len(raw)*6)

	var localCounts [256]uint8
	var usedIdx [64]uint8

	for _, row := range raw {
		usedLen := 0
		var mask uint64
		runeLen := utf8.RuneCountInString(row.word)
		if runeLen > 255 {
			runeLen = 255
		}

		for _, r := range row.word {
			idx, ok := eng.lookupRune(normalizeRune(r))
			if !ok {
				continue
			}
			if localCounts[idx] == 0 && usedLen < len(usedIdx) {
				usedIdx[usedLen] = idx
				usedLen++
			}
			if localCounts[idx] < 255 {
				localCounts[idx]++
			}
			bit := idx
			if bit > 63 {
				bit = 63
			}
			mask |= uint64(1) << bit
		}

		off := uint32(len(eng.countsArena))
		for i := 0; i < usedLen; i++ {
			idx := usedIdx[i]
			eng.countsArena = append(eng.countsArena, CharCount{
				Idx: idx,
				Cnt: localCounts[idx],
			})
			localCounts[idx] = 0
		}

		entry := WordEntry{
			Word:      row.word,
			Mask:      mask,
			CountsOff: off,
			CountsLen: uint8(usedLen),
			RuneLen:   uint8(runeLen),
		}

		if row.category != CategoryInsults {
			eng.allNonInsult = append(eng.allNonInsult, entry)
		}
		eng.byCategory[row.category] = append(eng.byCategory[row.category], entry)
	}

	// Sort each slice stably by RuneLen ascending so length filters can binary-search.
	sort.SliceStable(eng.allNonInsult, func(i, j int) bool {
		return eng.allNonInsult[i].RuneLen < eng.allNonInsult[j].RuneLen
	})
	for cat, list := range eng.byCategory {
		sort.SliceStable(list, func(i, j int) bool {
			return list[i].RuneLen < list[j].RuneLen
		})
		eng.byCategory[cat] = list
	}

	return eng, nil
}

func (e *Engine) lookupRune(r rune) (uint8, bool) {
	if r >= 0 && r < 128 {
		idx := e.asciiIdx[r]
		return idx, idx != 255
	}
	if r >= 0x0600 && r <= 0x06FF {
		idx := e.persianIdx[r-0x0600]
		return idx, idx != 255
	}
	idx, ok := e.charToIdx[r]
	return idx, ok
}

// Search executes a search query and appends matching words to dst.
// Returns the updated dst slice, or a ValidationError if input validation fails.
func (e *Engine) Search(letters, lengthStr, category string, dst []string) ([]string, *ValidationError) {
	letters = strings.TrimSpace(letters)
	lengthStr = strings.TrimSpace(lengthStr)
	category = strings.TrimSpace(category)

	lengthFilter := 0
	if lengthStr != "" {
		if v, err := strconv.Atoi(lengthStr); err == nil && v > 0 {
			lengthFilter = v
		}
	}

	searchMode := "anagram"
	searchTerm := letters
	if len(letters) > 2 && letters[0] == '#' && letters[len(letters)-1] == '#' {
		searchMode = "startswith"
		searchTerm = letters[1 : len(letters)-1]
	} else if len(letters) > 2 && letters[0] == '@' && letters[len(letters)-1] == '@' {
		searchMode = "endswith"
		searchTerm = letters[1 : len(letters)-1]
	}

	if letters == "" && lengthFilter == 0 && (category == "" || category == CategoryAll) {
		return dst, &ValidationError{
			Message: "حداقل یکی از فیلدهای حروف یا طول یا دسته‌بندی خاص را وارد کنید.",
			Fields:  []string{"lettersInput", "lengthInput", "categorySelect"},
		}
	}

	if letters == "" && category != CategoryAll && lengthFilter == 0 {
		return dst, &ValidationError{
			Message: "برای جستجو در یک دسته‌بندی یکی از فیلد های طول یا حروف را پر کنید.",
			Fields:  []string{"lettersInput", "lengthInput"},
		}
	}

	var entries []WordEntry
	if category != "" && category != CategoryAll {
		entries = e.byCategory[category]
	} else {
		entries = e.allNonInsult
	}

	if len(entries) == 0 {
		return dst, nil
	}

	// Narrow slice range by RuneLen using binary search.
	startIdx := 0
	endIdx := len(entries)

	if lengthFilter > 0 {
		if lengthFilter > 255 {
			return dst, nil
		}
		target := uint8(lengthFilter)
		startIdx = sort.Search(len(entries), func(i int) bool {
			return entries[i].RuneLen >= target
		})
		endIdx = sort.Search(len(entries), func(i int) bool {
			return entries[i].RuneLen > target
		})
	} else if letters != "" && searchMode == "anagram" {
		maxLen := utf8.RuneCountInString(searchTerm)
		if maxLen < 255 {
			target := uint8(maxLen)
			endIdx = sort.Search(len(entries), func(i int) bool {
				return entries[i].RuneLen > target
			})
		}
	}

	if startIdx >= endIdx {
		return dst, nil
	}
	sub := entries[startIdx:endIdx]

	if letters == "" {
		for i := range sub {
			dst = append(dst, sub[i].Word)
		}
		return dst, nil
	}

	switch searchMode {
	case "startswith":
		for i := range sub {
			if strings.HasPrefix(sub[i].Word, searchTerm) {
				dst = append(dst, sub[i].Word)
			}
		}
	case "endswith":
		for i := range sub {
			if strings.HasSuffix(sub[i].Word, searchTerm) {
				dst = append(dst, sub[i].Word)
			}
		}
	default: // anagram
		var queryMask uint64
		var queryCounts [256]uint8
		for _, r := range searchTerm {
			idx, ok := e.lookupRune(normalizeRune(r))
			if !ok {
				continue
			}
			if queryCounts[idx] < 255 {
				queryCounts[idx]++
			}
			bit := idx
			if bit > 63 {
				bit = 63
			}
			queryMask |= uint64(1) << bit
		}

		arena := e.countsArena
		for i := range sub {
			w := &sub[i]
			if (w.Mask & queryMask) != w.Mask {
				continue
			}
			off := w.CountsOff
			cntLen := uint32(w.CountsLen)
			ok := true
			for j := uint32(0); j < cntLen; j++ {
				cc := arena[off+j]
				if queryCounts[cc.Idx] < cc.Cnt {
					ok = false
					break
				}
			}
			if ok {
				dst = append(dst, w.Word)
			}
		}
	}

	return dst, nil
}
