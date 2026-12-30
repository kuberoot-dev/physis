package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// input is a file of the benchmarks, taken from its publisher and not
// redistributed by us.
type input struct{ path, url, sha256 string }

const (
	gset   = "https://web.stanford.edu/~yyye/yyye/Gset/"
	digits = "https://archive.ics.uci.edu/ml/machine-learning-databases/optdigits/"
)

var inputs = []input{
	{"digits/optdigits.tra", digits + "optdigits.tra", "e1b683cc211604fe8fd8c4417e6a69f31380e0c61d4af22e93cc21e9257ffedd"},
	{"digits/optdigits.tes", digits + "optdigits.tes", "6ebb3d2fee246a4e99363262ddf8a00a3c41bee6014c373ed9d9216ba7f651b8"},
	{"gset/G1", gset + "G1", "73bf704d8ffc55ba42260ab4cb659e3dcb6e729be70404d2cf476ba4e46d1665"},
	{"gset/G2", gset + "G2", "732d57480a0151e81253a08535da539ff579f77dbc8673d2b58f4b051f6ccdac"},
	{"gset/G11", gset + "G11", "c2a760d2926db4fefd23b25c098dcd6311f711b355dbd1cc689fa25660c73174"},
	{"gset/G14", gset + "G14", "dc769b978a40d458f693d5bd2cf8b8cceabd430b8e976204746696179c3d5945"},
	{"gset/G22", gset + "G22", "9baeee06eb147b1c9ca42b43be86592d4e6fc60784a85af9be5b63d1362ef28e"},
	{"gset/G43", gset + "G43", "9af5445b4b066cbf1eabe218d4e0d907cb6f211651cae557c761ec344dc37be8"},
}

// maxInput bounds a download; the largest input has 0.8 MB.
const maxInput = 8 << 20

// prepareData makes the data directory and puts the reference cuts into it.
func prepareData(dir, bestFound string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if bestFound == "" {
		return nil
	}
	b, err := os.ReadFile(bestFound)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "best-found.json"), b, 0o644)
}

// fetchInputs downloads what is missing, again after retry until it has
// everything, and then calls done.
func fetchInputs(ctx context.Context, c *http.Client, dir string, want []input, retry time.Duration, done func()) {
	for {
		missing := 0
		for _, in := range want {
			if err := fetchInput(ctx, c, dir, in); err != nil {
				missing++
				log.Printf("%s: %v; retrying in %s", in.path, err, retry)
			}
		}
		if missing == 0 {
			done()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

func fetchInput(ctx context.Context, c *http.Client, dir string, in input) error {
	path := filepath.Join(dir, in.path)
	if _, err := os.Stat(path); err == nil {
		return nil // checked when it was written
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, in.url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxInput))
	if err := errors.Join(err, resp.Body.Close()); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", in.url, resp.Status)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != in.sha256 {
		return fmt.Errorf("%s: the file is not the one the results were made with (SHA-256 %x)", in.url, sum)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path+".part", b, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}
