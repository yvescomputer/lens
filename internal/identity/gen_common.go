//go:build ignore

// Builds common.bin from a frequency-sorted password list (one per line):
//
//	go run gen_common.go < xato-net-10-million-passwords-1000000.txt
//
// The checked-in file was made from that list in github.com/danielmiessler/SecLists (MIT).
// It holds the first 5 bytes of the SHA-256 of each entry, sorted, so the repository does not
// carry the passwords themselves.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"log"
	"os"
	"slices"
	"strings"
)

func main() {
	const maxLong, maxBases = 20000, 4000
	long, bases := 0, 0
	seen := map[string]bool{}
	var out [][]byte
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		p := strings.ToLower(in.Text())
		letters := strings.Trim(p, "abcdefghijklmnopqrstuvwxyz") == ""
		isLong := len(p) >= 12
		switch {
		case seen[p]:
			continue
		case isLong && long < maxLong:
			long++
		case !isLong && letters && len(p) >= 5 && bases < maxBases:
			bases++
		default:
			continue
		}
		seen[p] = true
		h := sha256.Sum256([]byte(p))
		out = append(out, h[:5])
	}
	if err := in.Err(); err != nil {
		log.Fatal(err)
	}
	slices.SortFunc(out, bytes.Compare)
	if err := os.WriteFile("common.bin", bytes.Join(out, nil), 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("%d long passwords, %d base words", long, bases)
}
