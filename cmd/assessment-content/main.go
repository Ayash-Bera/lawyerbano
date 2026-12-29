package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
)

func run(args []string, out, diagnostic io.Writer) int {
	flags := flag.NewFlagSet("assessment-content", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	path := flags.String("file", "", "private content package JSON file; validation only")
	if flags.Parse(args) != nil || *path == "" || flags.NArg() != 0 {
		fmt.Fprintln(diagnostic, "usage: assessment-content -file /private/package.json")
		return 2
	}
	info, err := os.Lstat(*path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		fmt.Fprintln(diagnostic, "content input must be a private regular file with no group/other permissions")
		return 1
	}
	f, err := os.Open(*path)
	if err != nil {
		fmt.Fprintln(diagnostic, "cannot open content input")
		return 1
	}
	defer f.Close()
	p, err := assessments.DecodeContent(f)
	if err != nil {
		fmt.Fprintln(diagnostic, err)
		return 1
	}
	fmt.Fprintf(out, "Validated package v%d: %d drafts, %d publication requests. No network or database changes.\n", p.Version, len(p.Drafts), len(p.Publications))
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
