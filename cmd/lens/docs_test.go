package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every lens command shown in the docs must name a command, subcommand and flags that exist.
func TestCommandsInDocsExist(t *testing.T) {
	files, _ := filepath.Glob("../../docs/site/*.md")
	skillFiles, _ := filepath.Glob("../../skills/*/*.md")
	skillRefs, _ := filepath.Glob("../../skills/*/references/*.md")
	files = append(files, "../../README.md")
	files = append(files, skillFiles...)
	files = append(files, skillRefs...)
	block := regexp.MustCompile("(?ms)^```sh\n(.*?)^```$")
	n := 0
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range block.FindAllStringSubmatch(string(b), -1) {
			for _, line := range strings.Split(strings.ReplaceAll(m[1], "\\\n", " "), "\n") {
				for _, words := range pipeline(line) {
					if len(words) < 2 || words[0] != "lens" {
						continue
					}
					n++
					if err := checkCommand(words[1:]); err != nil {
						t.Errorf("%s: %s: %v", filepath.Base(file), line, err)
					}
				}
			}
		}
	}
	for _, c := range commands {
		for _, line := range strings.Split(strings.ReplaceAll(c.examples, "\\\n", " "), "\n") {
			for _, words := range pipeline(line) {
				if len(words) > 1 && words[0] == "lens" {
					if err := checkCommand(words[1:]); err != nil {
						t.Errorf("help %s: %s: %v", c.name, line, err)
					}
				}
			}
		}
	}
	if n < 20 {
		t.Errorf("found only %d commands, so this test probably looks in the wrong place", n)
	}
}

func checkCommand(args []string) error {
	c := find(args[0])
	if c == nil {
		if args[0] == "help" {
			return nil
		}
		return errors.New("no such command")
	}
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if c.flags != nil {
		c.flags(fs)
	}
	fs.Bool("json", false, "")
	fs.String("url", "", "")
	fs.String("org", "", "")
	var pos []string
	for args = args[1:]; ; {
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	if len(c.subs) > 0 && len(pos) > 0 && !slices.Contains(c.subs, pos[0]) {
		return errors.New("no such subcommand: " + pos[0])
	}
	return nil
}

// pipeline splits a shell line into commands and words. It knows quotes, | > < and comments.
func pipeline(line string) [][]string {
	out := [][]string{nil}
	word, in, has := "", rune(0), false
	end := func() {
		if has {
			out[len(out)-1] = append(out[len(out)-1], word)
		}
		word, has = "", false
	}
	for _, r := range line {
		switch {
		case in != 0:
			if r == in {
				in = 0
			} else {
				word += string(r)
			}
		case r == '\'' || r == '"':
			in, has = r, true
		case r == '#' && !has:
			return out
		case r == '|' || r == '>' || r == '<':
			end()
			out = append(out, nil)
		case r == ' ':
			end()
		default:
			word, has = word+string(r), true
		}
	}
	end()
	return out
}
