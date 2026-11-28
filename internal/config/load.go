package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// File names inside the config directory.
const (
	MasterCVFile     = "master_cv.yaml"
	ProfileRulesFile = "profile_rules.yaml"
	QAMemoryFile     = "qa_memory.yaml"
	EngineFile       = "engine.yaml"
)

// decodeStrict decodes a YAML file into v, rejecting unknown keys so typos in
// hand-edited files fail loudly instead of being silently ignored.
func decodeStrict(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return decodeStrictData(path, data, v)
}

// decodeStrictData is decodeStrict on the bytes already read from path.
func decodeStrictData(path string, data []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// Bundle is every config file of a project, loaded on demand by commands.
type Bundle struct {
	Dir    string
	Engine *Engine
	Rules  *ProfileRules
	CV     *MasterCV
	QA     *QAMemory
}

// Path returns the path of a file inside the config directory.
func (b *Bundle) Path(name string) string { return filepath.Join(b.Dir, name) }

// Needs selects which files LoadBundle must load.
type Needs struct {
	Rules, CV, QA bool
}

// LoadBundle loads engine.yaml (optional, defaults when absent) plus the files
// requested in needs.
func LoadBundle(dir string, needs Needs) (*Bundle, error) {
	b := &Bundle{Dir: dir}
	var err error
	if b.Engine, err = LoadEngine(b.Path(EngineFile)); err != nil {
		return nil, err
	}
	var errs []error
	if needs.Rules {
		if b.Rules, err = LoadProfileRules(b.Path(ProfileRulesFile)); err != nil {
			errs = append(errs, err)
		}
	}
	if needs.CV {
		if b.CV, err = LoadMasterCV(b.Path(MasterCVFile)); err != nil {
			errs = append(errs, err)
		}
	}
	if needs.QA {
		if b.QA, err = LoadQAMemory(b.Path(QAMemoryFile)); err != nil {
			errs = append(errs, err)
		}
	}
	return b, errors.Join(errs...)
}

// validationErrors accumulates field problems into one error.
type validationErrors struct {
	file string
	msgs []string
}

func (v *validationErrors) addf(format string, args ...any) {
	v.msgs = append(v.msgs, fmt.Sprintf(format, args...))
}

func (v *validationErrors) err() error {
	if len(v.msgs) == 0 {
		return nil
	}
	return fmt.Errorf("%s: %s", v.file, strings.Join(v.msgs, "; "))
}

// isPlaceholder reports values copied from the examples and never edited.
func isPlaceholder(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || (strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">"))
}
