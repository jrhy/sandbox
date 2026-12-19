package wordle

import (
	"bufio"
	"bytes"
	"embed"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	GREEN  = 32
	YELLOW = 33
)

var Verbose = false

//go:embed 5letter_freq.txt
//go:embed corncob_lowercase.txt
var content embed.FS

type Candidate struct {
	Freq int
	Word string
}

type Guess struct {
	Word   string
	Yellow string
	Green  string
}

func NewGuess(word string) Guess {
	return Guess{Word: word, Yellow: ".....", Green: "....."}
}

func GetCandidates(guesses []Guess) ([]Candidate, error) {
	if Verbose {
		fmt.Printf("\nCandidates:\n")
	}
	colours := ColourizeGuesses(guesses)
	candidates, mustContain := findCandidates(guesses, colours)
	for i := range candidates {
		if Verbose {
			fmt.Printf("letter %d: ", i+1)
		}
		for k := 'A'; k <= 'Z'; k++ {
			c := ' '
			if _, ok := candidates[i][k]; ok {
				c = k
			}
			if Verbose {
				fmt.Printf("%c", c)
			}
		}
		if Verbose {
			fmt.Printf("\n")
		}
	}
	if Verbose {
		fmt.Printf("unknown position: %s\n", mustContain)
	}
	var pattern strings.Builder
	for i := range candidates {
		var s strings.Builder
		for k := 'A'; k <= 'Z'; k++ {
			if _, ok := candidates[i][k]; ok {
				s.WriteString(strings.ToLower(string(k)))
			}
		}
		if s.Len() > 1 {
			pattern.WriteString("[" + s.String() + "]")
		} else {
			pattern.WriteString(s.String())
		}
	}
	if Verbose {
		fmt.Printf("searching corncob list for %s\n", pattern.String())
	}
	corncobMatches := mustGrep(regexp.MustCompile(`^`+pattern.String()+`$`), "corncob_lowercase.txt")
	pattern.Reset()
	for _, match := range corncobMatches {
		if missingRequired(match, mustContain) {
			continue
		}
		// Positional filtering over-approximates repeated-letter clues.
		if !matchesGuesses(match, guesses, colours) {
			if Verbose {
				fmt.Printf("kicking out %s due to duplicate-letter constraints\n", match)
			}
			continue
		} else if Verbose {
			fmt.Printf("corncob %s\n", match)
		}
		if pattern.Len() > 0 {
			pattern.WriteString("|")
		}
		pattern.WriteString(match)
	}
	if pattern.Len() == 0 {
		if Verbose {
			fmt.Printf("all matches eliminated\n")
		}
		return nil, nil
	}
	if Verbose {
		fmt.Printf("searching 5letter_freq list for %s\n", pattern.String())
	}
	freqMatches := mustGrep(regexp.MustCompile(pattern.String()), "5letter_freq.txt")
	res := make([]Candidate, len(freqMatches))
	for i := range freqMatches {
		part := strings.Split(freqMatches[i], " ")
		if len(part) != 2 {
			return nil, fmt.Errorf("malformed match %d: '%s'", i, freqMatches[i])
		}
		freq, err := strconv.Atoi(part[0])
		if err != nil {
			return nil, fmt.Errorf("malformed match %d: freq '%s' is not a number", i, part[0])
		}
		res[i] = Candidate{
			Freq: freq,
			Word: part[1],
		}
	}
	return res, nil
}

func missingRequired(match, mustContain string) bool {
	for _, c := range mustContain {
		if !strings.Contains(match, strings.ToLower(string(c))) {
			if Verbose {
				fmt.Printf("kicking out %s due to lack of %s\n", match, string(c))
			}
			return true
		}
	}
	return false
}

func ParseGuesses(b []byte) ([]Guess, error) {
	scanner := bufio.NewScanner(bytes.NewReader(b))
	var guesses []Guess
	for scanner.Scan() {
		l := scanner.Text()
		if strings.HasPrefix(l, "#") {
			continue
		}
		if len(l) == 0 {
			continue
		}
		cols := strings.Split(l, "\t")
		var word, yellow, green string
		word = cols[0]
		if len(cols) > 1 {
			yellow = cols[1]
		}
		if len(cols) > 2 {
			green = cols[2]
		}
		guesses = append(guesses, Guess{Word: word, Yellow: yellow, Green: green})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return guesses, nil
}

func NormalizeGuesses(guesses []Guess) error {
	for i := range guesses {
		g := &guesses[i]
		g.Word = strings.ToUpper(g.Word)
		g.Yellow = strings.ToUpper(g.Yellow)
		if err := checkTemplate(g.Word, g.Yellow); err != nil {
			return fmt.Errorf("guess %d: yellow %w", i+1, err)
		}
		g.Green = strings.ToUpper(g.Green)
		if err := checkTemplate(g.Word, g.Green); err != nil {
			return fmt.Errorf("guess %d: green %w", i+1, err)
		}
	}
	return nil
}

func checkTemplate(word, template string) error {
	if len(template) > len(word) {
		return errors.New("template is longer than guess")
	}
	for i, c := range template {
		if c >= 'A' && c <= 'Z' && c != rune(word[i]) {
			return fmt.Errorf("template and word letter %d mismatch, %c vs %c", i+1, template[i], word[i])
		}
	}
	return nil
}

func ColourizeGuesses(guesses []Guess) [][]int {
	colours := make([][]int, len(guesses))
	for i, g := range guesses {
		c := make([]int, len(g.Word))
		applyColours(c, g.Word, g.Yellow, YELLOW)
		applyColours(c, g.Word, g.Green, GREEN)
		colours[i] = c
	}
	return colours
}

func matchesGuesses(candidate string, guesses []Guess, colours [][]int) bool {
	for i, guess := range guesses {
		if !sameColours(scoreGuess(strings.ToUpper(candidate), guess.Word), colours[i]) {
			return false
		}
	}
	return true
}

func sameColours(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// scoreGuess applies greens before yellows, so repeated letters consume only
// the number of unmatched copies available in the target.
func scoreGuess(target, guess string) []int {
	colours := make([]int, len(guess))
	remaining := make(map[byte]int)
	for i := range guess {
		if guess[i] == target[i] {
			colours[i] = GREEN
			continue
		}
		remaining[target[i]]++
	}
	for i := range guess {
		if colours[i] == GREEN {
			continue
		}
		if remaining[guess[i]] > 0 {
			colours[i] = YELLOW
			remaining[guess[i]]--
		}
	}
	return colours
}

func ANSIGuesses(guesses []Guess, colours [][]int) string {
	var res strings.Builder
	for i := range guesses {
		res.WriteString(colourizeWord(guesses[i].Word, colours[i]) + "\n")
	}
	return res.String()
}

func applyColours(c []int, word, template string, colour int) {
	for i := range word {
		if len(template) <= i {
			break
		}
		if template[i] >= 'A' && template[i] <= 'Z' && template[i] == word[i] {
			c[i] = colour
		}
	}
}

func colourizeWord(word string, colours []int) string {
	var cur int
	var res strings.Builder
	for i := range word {
		if colours[i] != cur {
			if colours[i] > 0 {
				res.WriteString(ansi(colours[i]))
			} else {
				res.WriteString(ansiOff())
			}
			cur = colours[i]
		}
		res.WriteByte(word[i])
	}
	if cur != 0 {
		res.WriteString(ansiOff())
	}
	return res.String()
}

func ansi(c int) string { return "\033[" + strconv.Itoa(c) + "m" }

func ansiOff() string { return "\033[0m" }

func findCandidates(guesses []Guess, colours [][]int) ([]map[rune]struct{}, string) {
	candidates := make([]map[rune]struct{}, 5)
	var mustContain string
	for i := range 5 {
		candidates[i] = allLetters()
	}
	for i := range guesses {
		word := guesses[i].Word
		for j, c := range colours[i] {
			letter := rune(word[j])
			switch c {
			case 0:
				if alreadyApplied(word[:j+1], letter) {
					if Verbose {
						fmt.Printf("%c was already applied before position %d\n", letter, j)
					}
					delete(candidates[j], letter)
				} else {
					for n, m := range candidates {
						if Verbose {
							fmt.Printf("removing %c for position %d\n", letter, n)
						}
						delete(m, letter)
					}
				}
			case YELLOW:
				if Verbose {
					fmt.Printf("removing %c for position %d\n", letter, j)
				}
				delete(candidates[j], letter)
				if !strings.Contains(mustContain, string(letter)) {
					mustContain += string(letter)
				}
			case GREEN:
				candidates[j] = map[rune]struct{}{letter: struct{}{}}
			}
		}
	}
	return candidates, mustContain
}

func alreadyApplied(word string, letter rune) bool {
	return strings.Count(word, string(letter)) > 1
}
func allLetters() map[rune]struct{} {
	res := make(map[rune]struct{})
	for c := 'A'; c <= 'Z'; c++ {
		res[c] = struct{}{}
	}
	return res
}

func mustGrep(exp *regexp.Regexp, path string) []string {
	var res []string
	f, err := content.ReadFile(path)
	if err != nil {
		panic(fmt.Errorf("embedded %s: %w", path, err))
	}
	scanner := bufio.NewScanner(bytes.NewReader(f))
	for scanner.Scan() {
		word := scanner.Text()
		if exp.MatchString(word) {
			res = append(res, word)
		}
	}
	return res
}

func LoadGuesses(guessFile string) ([]Guess, error) {
	data, err := os.ReadFile(guessFile)
	if err != nil {
		return nil, err
	}
	guesses, err := ParseGuesses(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", guessFile, err)
	}
	if err := NormalizeGuesses(guesses); err != nil {
		return nil, err
	}
	return guesses, nil
}

func GuessesForTarget(word string, guesses []string) ([]Guess, error) {
	res := make([]Guess, len(guesses))
	word = strings.ToUpper(word)
	for i, g := range guesses {
		guess := NewGuess(strings.ToUpper(g))
		colours := scoreGuess(word, guess.Word)
		for j, colour := range colours {
			if colour == GREEN {
				b := []byte(guess.Green)
				b[j] = guess.Word[j]
				guess.Green = string(b)
			} else if colour == YELLOW {
				b := []byte(guess.Yellow)
				b[j] = guess.Word[j]
				guess.Yellow = string(b)
			}
		}
		res[i] = guess
	}
	return res, nil
}
