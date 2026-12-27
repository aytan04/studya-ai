// Package textnorm puts a text in the form in which two texts are compared,
// so that two texts that differ only in case, in spaces, in punctuation or
// in the way a letter was typed count as the same: a student's short answer
// and the correct one (package quiz), or the fronts of two flashcards.
//
// Azerbaijani needs more than strings.ToLower: see fold.
package textnorm

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Normalize is s as two texts are compared: fold, then without punctuation
// (unicode.IsPunct), with each run of spaces made one space, and trimmed.
// So "Bakı", "BAKI", " baki. " and "Baki" are all "baki".
//
// A punctuation mark between two digits becomes a space instead, so that a
// number keeps its parts: "3.14" is "3 14", not "314", and "3,14" is the
// same as "3.14". So "1,000" and "1000" differ, as "1 000" and "1000" do.
func Normalize(s string) string {
	runes := []rune(fold(s))
	var b strings.Builder
	for i, r := range runes {
		if !unicode.IsPunct(r) {
			b.WriteRune(r)
			continue
		}
		if i > 0 && i < len(runes)-1 && unicode.IsDigit(runes[i-1]) && unicode.IsDigit(runes[i+1]) {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// Squeeze is s after fold, without any spaces: a multiple-choice answer is
// compared by it, so that one that differs from the option only in case or
// spaces is right.
func Squeeze(s string) string {
	return strings.Join(strings.Fields(fold(s)), "")
}

// DotAbove is U+0307, a dot above written as a character of its own.
const DotAbove rune = 0x0307

// fold is s in the form in which two texts are compared:
//
//  1. In Unicode NFC (norm.NFC): a letter typed as one character, or as a
//     letter and a mark ("ş" as "s" and a cedilla), is the same.
//  2. In lower case by the Azerbaijani rules (unicode.AzeriCase): "İ" is
//     "i" and "I" is "ı". Go's plain strings.ToLower would make "I" an "i".
//  3. With "ı" the same letter as "i": people often type "Baki" for "Bakı".
//  4. Without a dot above that is still there after step 1: JavaScript
//     lowers "İ" to "i" and that dot, which NFC cannot join into one letter.
func fold(s string) string {
	s = strings.ToLowerSpecial(unicode.AzeriCase, norm.NFC.String(s))
	return strings.Map(func(r rune) rune {
		switch r {
		case 'ı':
			return 'i'
		case DotAbove:
			return -1
		}
		return r
	}, s)
}
