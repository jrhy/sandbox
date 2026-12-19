package main

import (
	"fmt"
	"os"

	flags "github.com/jessevdk/go-flags"

	"github.com/jrhy/sandbox/wordle"
)

type Flags struct {
	GuessFile  string   `short:"f"`
	TargetWord string   `long:"target" short:"t"`
	Guesses    []string `short:"g"`
	Verbose    bool     `short:"v"`
}

func main() {
	var f Flags
	p := flags.NewParser(&f, 0)
	_, err := p.Parse()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if (f.GuessFile != "" && f.TargetWord != "") ||
		(f.GuessFile == "" && f.TargetWord == "") {
		fmt.Fprintln(os.Stderr, "usage: wordle -f <guessfile>")
		fmt.Fprintln(os.Stderr, "usage: wordle -t/--target word -g guess...")
		os.Exit(1)
	}
	if f.Verbose {
		wordle.Verbose = true
	}
	var guesses []wordle.Guess
	if f.GuessFile != "" {
		guesses, err = wordle.LoadGuesses(f.GuessFile)
	} else if f.TargetWord != "" {
		guesses, err = wordle.GuessesForTarget(f.TargetWord, f.Guesses)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", os.Args[0], err)
		os.Exit(1)
	}
	colours := wordle.ColourizeGuesses(guesses)
	fmt.Printf("%s\n", wordle.ANSIGuesses(guesses, colours))
	candidates, err := wordle.GetCandidates(guesses)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, c := range candidates {
		fmt.Printf("%v\n", c)
	}
}
