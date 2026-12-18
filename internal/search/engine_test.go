package search

import (
	"path/filepath"
	"sync"
	"testing"
)

func loadTestEngine(t *testing.T) *Engine {
	t.Helper()
	dbPath := filepath.Join("..", "..", "words.db")
	eng, err := LoadFromSQLite(dbPath)
	if err != nil {
		t.Fatalf("LoadFromSQLite failed: %v", err)
	}
	return eng
}

func TestSearchModesAndValidation(t *testing.T) {
	eng := loadTestEngine(t)

	// Validation: empty query
	if _, vErr := eng.Search("", "", "همه", nil); vErr == nil {
		t.Fatal("expected validation error for empty query")
	}

	// Validation: specific category without letters or length
	if _, vErr := eng.Search("", "", "آمیرزا", nil); vErr == nil {
		t.Fatal("expected validation error for category-only query")
	}

	// Validation: invalid/negative length treated as unset -> triggers validation
	if _, vErr := eng.Search("", "-5", "همه", nil); vErr == nil {
		t.Fatal("expected validation error for negative length with no letters")
	}
	if _, vErr := eng.Search("", "abc", "همه", nil); vErr == nil {
		t.Fatal("expected validation error for non-numeric length with no letters")
	}

	cases := []struct {
		name     string
		letters  string
		length   string
		category string
		wantLen  int
	}{
		{"Anagram 5 letters", "ابرتس", "", "همه", 33},
		{"Anagram 8 letters", "ابرتسمین", "", "همه", 247},
		{"Startswith", "#اب#", "", "همه", 32},
		{"Endswith", "@ان@", "", "همه", 353},
		{"Length + Category", "", "4", "آمیرزا", 2206},
		{"Anagram + Length", "برذال", "3", "همه", 11},
		{"Insults category", "اب", "", "فحش ها", 0},
		{"Unknown category", "ابرتس", "", "دسته_ناموجود", 0},
		{"Trimmed whitespace", "  ابرتس  ", "  ", "  همه  ", 33},
		{"Oversized length", "", "999", "آمیرزا", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, vErr := eng.Search(tc.letters, tc.length, tc.category, nil)
			if vErr != nil {
				t.Fatalf("unexpected validation error: %+v", vErr)
			}
			if len(res) != tc.wantLen {
				t.Fatalf("got %d results, want %d", len(res), tc.wantLen)
			}
		})
	}
}

func TestNormalizationAndMultiplicity(t *testing.T) {
	eng := loadTestEngine(t)

	// Arabic yeh / alef variants should normalize identically to Persian.
	resNorm, _ := eng.Search("آي", "", "همه", nil)
	resBase, _ := eng.Search("ای", "", "همه", nil)
	if len(resNorm) != len(resBase) {
		t.Fatalf("normalization mismatch: آي=%d vs ای=%d", len(resNorm), len(resBase))
	}

	// Single 'ب' should not match words requiring 'بب', whereas 'بب' can.
	resOne, _ := eng.Search("با", "", "همه", nil)
	resTwo, _ := eng.Search("ببا", "", "همه", nil)
	if len(resTwo) < len(resOne) {
		t.Fatalf("expected superset of results with extra letter: %d < %d", len(resTwo), len(resOne))
	}
}

func TestConcurrentSearch(t *testing.T) {
	eng := loadTestEngine(t)

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dst := make([]string, 0, 256)
			for i := 0; i < 50; i++ {
				var vErr *ValidationError
				dst, vErr = eng.Search("ابرتسمین", "", "همه", dst[:0])
				if vErr != nil || len(dst) != 247 {
					t.Errorf("concurrent search mismatch: len=%d err=%v", len(dst), vErr)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkSearchAnagram8(b *testing.B) {
	eng, err := LoadFromSQLite(filepath.Join("..", "..", "words.db"))
	if err != nil {
		b.Fatal(err)
	}
	dst := make([]string, 0, 512)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst, _ = eng.Search("ابرتسمین", "", "همه", dst[:0])
	}
}
