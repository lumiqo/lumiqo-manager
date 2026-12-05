package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const defaultNATSStreams = `{
  "LUMIQO_EVENTS": {"max_age": "720h", "max_bytes": 1073741824}
}
`

type natsStreamConfig struct {
	Name      string        `json:"name"`
	Subjects  []string      `json:"subjects"`
	Retention string        `json:"retention"`
	Storage   string        `json:"storage"`
	MaxAge    time.Duration `json:"max_age"`
	MaxBytes  int64         `json:"max_bytes"`
	Replicas  int           `json:"num_replicas"`
}

func loadNATSStream() (natsStreamConfig, error) {
	file, err := os.Open(natsConfig + "/streams.json")
	if err != nil {
		return natsStreamConfig{}, err
	}
	defer file.Close()
	return parseNATSStream(file)
}

func parseNATSStream(file io.Reader) (natsStreamConfig, error) {
	var limits map[string]struct {
		MaxAge   string `json:"max_age"`
		MaxBytes int64  `json:"max_bytes"`
	}
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&limits); err != nil {
		return natsStreamConfig{}, fmt.Errorf("invalid NATS streams.json: %w", err)
	}
	if _, legacy := limits["LUMIQO_TEST"]; legacy {
		return natsStreamConfig{}, errors.New("legacy NATS streams.json found; preserve the old installation and provision the shared-token configuration separately")
	}
	values, ok := limits["LUMIQO_EVENTS"]
	if err := decoder.Decode(new(any)); err != io.EOF || !ok || len(limits) != 1 {
		return natsStreamConfig{}, errors.New("streams.json must contain exactly LUMIQO_EVENTS")
	}
	age, err := time.ParseDuration(values.MaxAge)
	if err != nil || age <= 0 || values.MaxBytes <= 0 {
		return natsStreamConfig{}, errors.New("LUMIQO_EVENTS requires a positive max_age and max_bytes in streams.json")
	}
	return natsStreamConfig{
		Name: "LUMIQO_EVENTS", Subjects: []string{"lumiqo.events.>"},
		Storage: "file", Retention: "limits", Replicas: 1, MaxAge: age, MaxBytes: values.MaxBytes,
	}, nil
}

type natsStreamResponse struct {
	Config natsStreamConfig `json:"config"`
	Error  *struct {
		Code        int    `json:"err_code"`
		Description string `json:"description"`
	} `json:"error"`
}

func natsCLI(cli, url, token string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, append([]string{"--no-context", "--timeout", "2s"}, args...)...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "LANG=C.UTF-8",
		"NATS_URL=" + url, "NATS_TOKEN=" + token}
	return cmd.Output()
}

func natsStreamRequest(cli, url, token, name, operation, payload string) (natsStreamResponse, error) {
	var response natsStreamResponse
	out, err := natsCLI(cli, url, token, "request", "--raw", "--no-templates", "$JS.API.STREAM."+operation+"."+name, payload)
	if err != nil {
		return response, fmt.Errorf("%s %s request failed: %w", name, operation, err)
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return response, fmt.Errorf("decode %s %s response: %w", name, operation, err)
	}
	return response, nil
}

func checkNATSStream(want, got natsStreamConfig) error {
	var differences []string
	if got.Name != want.Name {
		differences = append(differences, fmt.Sprintf("name=%q (expected %q)", got.Name, want.Name))
	}
	if !slices.Equal(got.Subjects, want.Subjects) {
		differences = append(differences, fmt.Sprintf("subjects=%q (expected %q)", got.Subjects, want.Subjects))
	}
	if got.Storage != want.Storage || got.Retention != want.Retention || got.Replicas != want.Replicas {
		differences = append(differences, fmt.Sprintf("storage=%q retention=%q replicas=%d (expected file, limits, 1)", got.Storage, got.Retention, got.Replicas))
	}
	if got.MaxAge != want.MaxAge || got.MaxBytes != want.MaxBytes {
		differences = append(differences, fmt.Sprintf("max_age=%s max_bytes=%d (expected %s and %d)", got.MaxAge, got.MaxBytes, want.MaxAge, want.MaxBytes))
	}
	if len(differences) != 0 {
		return fmt.Errorf("stream %s differs: %s", want.Name, strings.Join(differences, ", "))
	}
	return nil
}

func initializeNATSStream(cli, url, token string, stream natsStreamConfig, stderr io.Writer) error {
	var response natsStreamResponse
	var err error
	for deadline := time.Now().Add(10 * time.Second); ; {
		response, err = natsStreamRequest(cli, url, token, stream.Name, "INFO", "{}")
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	if response.Error == nil {
		return checkNATSStream(stream, response.Config)
	}
	// Only JetStream's StreamNotFound code authorizes CREATE.
	if response.Error.Code != 10059 {
		return fmt.Errorf("inspect %s: %s", stream.Name, response.Error.Description)
	}
	data, err := json.Marshal(stream)
	if err != nil {
		return err
	}
	response, err = natsStreamRequest(cli, url, token, stream.Name, "CREATE", string(data))
	if err != nil {
		return err
	}
	if response.Error != nil {
		return fmt.Errorf("create %s: %s", stream.Name, response.Error.Description)
	}
	if err := checkNATSStream(stream, response.Config); err != nil {
		return err
	}
	fmt.Fprintln(stderr, "Created NATS stream", stream.Name)
	return nil
}
