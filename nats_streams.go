package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

const defaultNATSStreams = `{
  "LUMIQO_EVENTS": {"max_age": "720h", "max_bytes": 1073741824},
  "LUMIQO_TEST": {"max_age": "24h", "max_bytes": 104857600}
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

type natsStream struct {
	profile string
	config  natsStreamConfig
}

func loadNATSStreams() ([]natsStream, error) {
	file, err := os.Open(natsConfig + "/streams.json")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return parseNATSStreams(file)
}

func parseNATSStreams(file io.Reader) ([]natsStream, error) {
	var limits map[string]struct {
		MaxAge   string `json:"max_age"`
		MaxBytes int64  `json:"max_bytes"`
	}
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&limits); err != nil {
		return nil, fmt.Errorf("invalid NATS streams.json: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF || len(limits) != 2 {
		return nil, errors.New("streams.json must contain exactly LUMIQO_EVENTS and LUMIQO_TEST")
	}
	streams := []natsStream{
		{"admin", natsStreamConfig{Name: "LUMIQO_EVENTS", Subjects: []string{"lumiqo.events.>"}}},
		{"admin-test", natsStreamConfig{Name: "LUMIQO_TEST", Subjects: []string{"lumiqo.test.>"}}},
	}
	for i := range streams {
		config := &streams[i].config
		values := limits[config.Name]
		age, err := time.ParseDuration(values.MaxAge)
		if err != nil || age <= 0 || values.MaxBytes <= 0 {
			return nil, fmt.Errorf("%s requires a positive max_age and max_bytes in streams.json", config.Name)
		}
		config.MaxAge, config.MaxBytes = age, values.MaxBytes
		config.Storage, config.Retention, config.Replicas = "file", "limits", 1
	}
	return streams, nil
}

type natsStreamResponse struct {
	Config natsStreamConfig `json:"config"`
	Error  *struct {
		Code        int    `json:"err_code"`
		Description string `json:"description"`
	} `json:"error"`
}

func natsStreamRequest(stream natsStream, operation, payload string) (natsStreamResponse, error) {
	var response natsStreamResponse
	out, err := natsCommand(5*time.Second, natsRoot+"/current/nats", "--no-context",
		"--server", natsURL, "--nkey", natsConfig+"/keys/"+stream.profile+".nk", "--timeout", "2s",
		"request", "--raw", "--no-templates", "$JS.API.STREAM."+operation+"."+stream.config.Name, payload)
	if err != nil {
		return response, fmt.Errorf("%s %s request failed: %w", stream.config.Name, operation, err)
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return response, fmt.Errorf("decode %s %s response: %w", stream.config.Name, operation, err)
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

func initializeNATSStreams(streams []natsStream, stderr io.Writer) error {
	var missing []natsStream
	// Check both streams before creating either. Only the JetStream
	// StreamNotFound code authorizes CREATE.
	for _, stream := range streams {
		var response natsStreamResponse
		var err error
		for deadline := time.Now().Add(10 * time.Second); ; {
			response, err = natsStreamRequest(stream, "INFO", "{}")
			if err == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if err != nil {
			return err
		}
		if response.Error != nil {
			if response.Error.Code != 10059 {
				return fmt.Errorf("inspect %s: %s", stream.config.Name, response.Error.Description)
			}
			missing = append(missing, stream)
			continue
		}
		if err := checkNATSStream(stream.config, response.Config); err != nil {
			return err
		}
	}
	for _, stream := range missing {
		data, err := json.Marshal(stream.config)
		if err != nil {
			return err
		}
		response, err := natsStreamRequest(stream, "CREATE", string(data))
		if err != nil {
			return err
		}
		if response.Error != nil {
			return fmt.Errorf("create %s: %s", stream.config.Name, response.Error.Description)
		}
		if err := checkNATSStream(stream.config, response.Config); err != nil {
			return err
		}
		fmt.Fprintln(stderr, "Created NATS stream", stream.config.Name)
	}
	return nil
}
