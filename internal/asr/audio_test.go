package asr

import (
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestAudioToPCMBytes(t *testing.T) {
	orig := crispASRLoad
	t.Cleanup(func() { crispASRLoad = orig })

	var gotPath string
	var gotData []byte
	crispASRLoad = func(path string) ([]float32, error) {
		gotPath = path
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		gotData = data
		return []float32{0.25, -0.5}, nil
	}

	pcm, err := AudioToPCMBytes([]byte("opus-bytes"), 16000)
	if err != nil {
		t.Fatalf("AudioToPCMBytes: %v", err)
	}
	if want := []float32{0.25, -0.5}; !reflect.DeepEqual(pcm, want) {
		t.Fatalf("pcm = %v, want %v", pcm, want)
	}
	if string(gotData) != "opus-bytes" {
		t.Fatalf("loader received %q, want opus-bytes", gotData)
	}
	if _, err := os.Stat(gotPath); !os.IsNotExist(err) {
		t.Fatalf("temporary file %s was not removed: %v", gotPath, err)
	}
}

func TestAudioToPCMBytesRemovesTempOnError(t *testing.T) {
	orig := crispASRLoad
	t.Cleanup(func() { crispASRLoad = orig })

	var gotPath string
	crispASRLoad = func(path string) ([]float32, error) {
		gotPath = path
		return nil, errors.New("decode failed")
	}

	if _, err := AudioToPCMBytes([]byte("bad"), 16000); err == nil {
		t.Fatal("expected decode error")
	}
	if gotPath == "" {
		t.Fatal("loader was not called")
	}
	if _, err := os.Stat(gotPath); !os.IsNotExist(err) {
		t.Fatalf("temporary file %s was not removed: %v", gotPath, err)
	}
}

func TestAudioToPCM(t *testing.T) {
	orig := crispASRLoad
	t.Cleanup(func() { crispASRLoad = orig })

	var gotPath string
	crispASRLoad = func(path string) ([]float32, error) {
		gotPath = path
		return []float32{1}, nil
	}

	pcm, err := AudioToPCM("/tmp/input.opus", 16000)
	if err != nil {
		t.Fatalf("AudioToPCM: %v", err)
	}
	if gotPath != "/tmp/input.opus" {
		t.Fatalf("loader path = %q", gotPath)
	}
	if !reflect.DeepEqual(pcm, []float32{1}) {
		t.Fatalf("pcm = %v", pcm)
	}
}
