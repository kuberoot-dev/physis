package grid

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Sources of the series in a directory that cmd/physis-grid keeps.
const (
	SourceLive    = "live"    // Energy-Charts and the GB Carbon Intensity API
	SourceExample = "example" // invented numbers (Example)
)

// sourceFile sits next to the series and names where they come from.
const sourceFile = "SOURCE"

// WriteDir keeps the series of p in dir, one CSV for each zone, and names
// their source. Each file is replaced whole, so a reader never sees half.
func WriteDir(dir, source string, p *Provider) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := replace(filepath.Join(dir, sourceFile), func(f *os.File) error {
		_, err := fmt.Fprintln(f, source)
		return err
	}); err != nil {
		return err
	}
	for _, z := range p.Names() {
		s := p.Zones[z]
		if err := replace(filepath.Join(dir, z+".csv"), func(f *os.File) error { return s.WriteCSV(f) }); err != nil {
			return err
		}
	}
	return nil
}

func replace(path string, write func(*os.File) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // does nothing once the file is renamed
	if err := errors.Join(write(f), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// LoadPresent reads the zones a directory has a current series for. A zone
// without a file, or with a series that has ended, is left out: planning
// drops its substrates as GridUnavailable, and the others go on. It fails
// when no zone is left.
func LoadPresent(dir string, zones []string, now time.Time) (*Provider, error) {
	p := &Provider{Zones: map[string]*Series{}}
	var missing []error
	for _, z := range zones {
		one, err := LoadDir(dir, []string{z})
		switch {
		case errors.Is(err, os.ErrNotExist):
			missing = append(missing, fmt.Errorf("no data of zone %s yet", z))
		case err != nil:
			missing = append(missing, err)
		case !one.Zones[z].End().After(now):
			missing = append(missing, fmt.Errorf("the data of zone %s ends at %s", z, one.Zones[z].End().Format(time.RFC3339)))
		default:
			p.Zones[z] = one.Zones[z]
		}
	}
	if len(p.Zones) == 0 {
		return nil, errors.Join(missing...)
	}
	if b, err := os.ReadFile(filepath.Join(dir, sourceFile)); err == nil {
		p.Source = strings.TrimSpace(string(b))
	}
	return p, nil
}
