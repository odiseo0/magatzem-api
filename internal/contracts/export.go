package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

const (
	ArtifactErrorCodes     = "error-codes.json"
	ArtifactOpenAPI        = "openapi.json"
	ArtifactSchemas        = "schemas.json"
	ArtifactSyncOperations = "sync-operations.json"
)

// Artifact holds a deterministic contract file name and its formatted JSON bytes.
type Artifact struct {
	Name string
	Data []byte
}

// Artifacts builds all authoritative contracts/api-v1 JSON artifacts in canonical order.
func Artifacts() ([]Artifact, error) {
	defs, err := marshalDeterministic(BuildErrorCodesCatalog())
	if err != nil {
		return nil, fmt.Errorf("marshal %s: %w", ArtifactErrorCodes, err)
	}
	syncOps, err := marshalDeterministic(BuildSyncOperationsCatalog())
	if err != nil {
		return nil, fmt.Errorf("marshal %s: %w", ArtifactSyncOperations, err)
	}
	schemas, err := marshalDeterministic(BuildSchemasDocument())
	if err != nil {
		return nil, fmt.Errorf("marshal %s: %w", ArtifactSchemas, err)
	}
	openapi, err := marshalDeterministic(BuildOpenAPIDocument())
	if err != nil {
		return nil, fmt.Errorf("marshal %s: %w", ArtifactOpenAPI, err)
	}

	return []Artifact{
		{Name: ArtifactErrorCodes, Data: defs},
		{Name: ArtifactOpenAPI, Data: openapi},
		{Name: ArtifactSchemas, Data: schemas},
		{Name: ArtifactSyncOperations, Data: syncOps},
	}, nil
}

// Export writes all deterministic contract JSON files cleanly into dir.
func Export(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create contracts directory %q: %w", dir, err)
	}
	artifacts, err := Artifacts()
	if err != nil {
		return err
	}
	for _, a := range artifacts {
		target := filepath.Join(dir, a.Name)
		if err := os.WriteFile(target, a.Data, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", target, err)
		}
	}
	return nil
}

// Check verifies that dir contains exact byte-for-byte matches for every generated contract artifact
// and no unexpected .json files.
func Check(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("read contracts directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("read contracts directory %s: not a directory", dir)
	}

	artifacts, err := Artifacts()
	if err != nil {
		return err
	}
	expected := make(map[string][]byte, len(artifacts))
	for _, a := range artifacts {
		expected[a.Name] = a.Data
	}

	var errs []string
	for _, a := range artifacts {
		target := filepath.Join(dir, a.Name)
		actual, err := os.ReadFile(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fmt.Sprintf("missing contract artifact: %s", target))
				continue
			}
			errs = append(errs, fmt.Sprintf("read %s: %v", target, err))
			continue
		}
		if !bytes.Equal(actual, a.Data) {
			errs = append(errs, fmt.Sprintf("contract drift detected in %s (run `go run ./cmd/export-contracts`)", target))
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		errs = append(errs, fmt.Sprintf("read contracts directory %s: %v", dir, err))
	} else {
		var extras []string
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
				continue
			}
			if _, ok := expected[e.Name()]; !ok {
				extras = append(extras, e.Name())
			}
		}
		sort.Strings(extras)
		for _, extra := range extras {
			errs = append(errs, fmt.Sprintf("unexpected contract JSON file: %s", filepath.Join(dir, extra)))
		}
	}

	if len(errs) > 0 {
		return errors.New(joinErrors(errs))
	}
	return nil
}

func joinErrors(errs []string) string {
	var b bytes.Buffer
	for i, e := range errs {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(e)
	}
	return b.String()
}

func marshalDeterministic(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
