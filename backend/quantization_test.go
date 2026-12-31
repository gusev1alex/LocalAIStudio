package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func quantFixture(t *testing.T, path string, ft uint32) {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("GGUF")
	put := func(x any) {
		if e := binary.Write(&b, binary.LittleEndian, x); e != nil {
			t.Fatal(e)
		}
	}
	put(uint32(3))
	put(uint64(0))
	put(uint64(1))
	put(uint64(len("general.file_type")))
	b.WriteString("general.file_type")
	put(uint32(4))
	put(ft)
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, b.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
}

func TestQuantizationRecognizesPrequantizedFormats(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		id   uint32
		name string
	}{{15, "Q4_K_M"}, {19, "IQ2_XXS"}, {30, "IQ4_XS"}, {32, "BF16"}, {39, "NVFP4"}, {143, "PTQ1_0"}} {
		path := filepath.Join(dir, tc.name+".gguf")
		quantFixture(t, path, tc.id)
		q, e := ggufType(path)
		if e != nil || q.name != tc.name {
			t.Fatalf("%s: %#v %v", tc.name, q, e)
		}
	}
}

func TestQuantizationDoesNotPretendToRecoverPrecision(t *testing.T) {
	dir := t.TempDir()
	m := Model{Kind: "chat", ID: "test", Path: filepath.Join(dir, "model.gguf")}
	quantFixture(t, m.Path, 15)
	for _, target := range []string{"Q8_0", "Q6_K", "Q5_K_M", "Q4_K_M", "malicious"} {
		if _, _, e := allowedQuant(m, target); e == nil {
			t.Fatalf("accepted %s", target)
		}
	}
	for _, target := range []string{"Q4_K_S", "Q3_K_L", "Q3_K_M", "Q3_K_S", "Q2_K", "Q2_K_S"} {
		if _, _, e := allowedQuant(m, target); e != nil {
			t.Fatalf("%s: %v", target, e)
		}
	}
}

func TestQuantizationCachedVariantWithoutQuantizer(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	m := Model{Kind: "chat", ID: "test", Path: filepath.Join(dir, "model.gguf")}
	quantFixture(t, m.Path, 15)
	s := Studio{data: dir, llama: filepath.Join(dir, "llama-server")}
	opts := s.quantOptions(m, 4096)
	if len(opts) != 1 || !opts[0].Ready {
		t.Fatalf("without quantizer: %+v", opts)
	}
	target := variantPath(dir, m, "Q3_K_M")
	quantFixture(t, target, 12)
	opts = s.quantOptions(m, 4096)
	if len(opts) != 2 || opts[1].ID != "Q3_K_M" || !opts[1].Ready {
		t.Fatalf("cached options: %+v", opts)
	}
	effective, e := s.effectiveModel(m, ModelPolicy{Quantization: "Q3_K_M"})
	if e != nil || effective.Path != target {
		t.Fatalf("%+v %v", effective, e)
	}
	quantFixture(t, target, 11)
	if _, e = s.effectiveModel(m, ModelPolicy{Quantization: "Q3_K_M"}); e == nil {
		t.Fatal("wrong cached type accepted")
	}
	opts = s.quantOptions(m, 4096)
	if len(opts) != 1 {
		t.Fatalf("invalid cache offered: %+v", opts)
	}
}

func TestQuantizationUnavailableOriginal(t *testing.T) {
	m := Model{Kind: "chat", ID: "test", Path: filepath.Join(t.TempDir(), "missing.gguf")}
	s := Studio{}
	opts := s.quantOptions(m, 4096)
	if len(opts) != 1 || opts[0].Ready {
		t.Fatalf("missing weights advertised ready: %+v", opts)
	}
}
