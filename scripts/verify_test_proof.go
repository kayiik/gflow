//go:build ignore

// verify_test_proof verifies that `go test -json` actually executed at least
// -min passing tests with zero test or package failures (anti-silent-green CI
// check). Run `-self-test` to verify the negative controls reject 0-test and
// failing streams.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

type summary struct {
	passedTests int
	failedTests int
	failedPkgs  int
	passedPkgs  int
}

func evaluate(r io.Reader, minTests int) (summary, error) {
	var s summary
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\ufeff"))
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var ev testEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return s, fmt.Errorf("invalid go test -json line: %w", err)
		}
		switch ev.Action {
		case "pass":
			if ev.Test != "" {
				s.passedTests++
			} else if ev.Package != "" {
				s.passedPkgs++
			}
		case "fail":
			if ev.Test != "" {
				s.failedTests++
			} else if ev.Package != "" {
				s.failedPkgs++
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return s, fmt.Errorf("scan go test -json output: %w", err)
	}
	if s.failedTests > 0 || s.failedPkgs > 0 {
		return s, fmt.Errorf("suite failed: failed_tests=%d failed_pkgs=%d passed_tests=%d", s.failedTests, s.failedPkgs, s.passedTests)
	}
	if s.passedTests < minTests {
		return s, fmt.Errorf("silent-green guard: passed_tests=%d is below required minimum %d", s.passedTests, minTests)
	}
	return s, nil
}

func runSelfTest() error {
	// Negative control 1: empty / zero-test stream must fail.
	if _, err := evaluate(strings.NewReader(`{"Action":"pass","Package":"example/pkg"}`+"\n"), 1); err == nil {
		return fmt.Errorf("negative control failed: 0-test stream was accepted")
	}
	// Negative control 2: failing test must fail even if passed >= min.
	bad := "{\"Action\":\"pass\",\"Package\":\"p\",\"Test\":\"TestOK\"}\n{\"Action\":\"fail\",\"Package\":\"p\",\"Test\":\"TestBad\"}\n"
	if _, err := evaluate(strings.NewReader(bad), 1); err == nil {
		return fmt.Errorf("negative control failed: failing test stream was accepted")
	}
	// Positive control: passing test >= min must succeed.
	good := "{\"Action\":\"pass\",\"Package\":\"p\",\"Test\":\"TestOK\"}\n{\"Action\":\"pass\",\"Package\":\"p\"}\n"
	s, err := evaluate(strings.NewReader(good), 1)
	if err != nil || s.passedTests != 1 {
		return fmt.Errorf("positive control failed: summary=%+v err=%v", s, err)
	}
	return nil
}

func main() {
	minTests := flag.Int("min", 1, "Minimum number of passing tests required")
	filePath := flag.String("file", "", "Optional path to go test -json output (defaults to stdin)")
	selfTest := flag.Bool("self-test", false, "Run built-in negative and positive controls and exit")
	flag.Parse()

	if *selfTest {
		if err := runSelfTest(); err != nil {
			fmt.Fprintf(os.Stderr, "verify_test_proof self-test FAILED: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("verify_test_proof self-test PASSED (0-test and failing-test negative controls rejected)")
		return
	}

	var r io.Reader = os.Stdin
	if *filePath != "" {
		data, err := os.ReadFile(*filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read %s: %v\n", *filePath, err)
			os.Exit(1)
		}
		r = bytes.NewReader(data)
	}

	s, err := evaluate(r, *minTests)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify_test_proof FAILED: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("verify_test_proof PASSED: %d tests across %d packages (min=%d)\n", s.passedTests, s.passedPkgs, *minTests)
}
