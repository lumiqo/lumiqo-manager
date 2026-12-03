package main

import (
	_ "embed"
	"encoding/json"
)

//go:embed versions.lock.json
var versionsLock string

//go:embed update-policy.json
var updatePolicy string

var managedVersionLock = readVersionLock()

func readVersionLock() map[string]json.RawMessage {
	var lock struct {
		Tools map[string]json.RawMessage
	}
	if err := json.Unmarshal([]byte(versionsLock), &lock); err != nil {
		panic(err)
	}
	return lock.Tools
}

func lockedVersion(name string) string {
	var entry struct{ Version string }
	if err := json.Unmarshal(managedVersionLock[name], &entry); err != nil || entry.Version == "" {
		panic("missing locked version for " + name)
	}
	return entry.Version
}

func lockInputs(names ...string) string {
	entries := make(map[string]json.RawMessage, len(names))
	for _, name := range names {
		entries[name] = managedVersionLock[name]
	}
	data, err := json.Marshal(entries)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// Keep the environment metadata read by older Lumiqot Linux releases.
func runtimePolicy() string {
	var policy struct {
		MinimumAge int `json:"minimum_age_days"`
		Tools      map[string]struct{ Major int }
	}
	if err := json.Unmarshal([]byte(updatePolicy), &policy); err != nil {
		panic(err)
	}
	data, err := json.Marshal(map[string]int{
		"nodeMajor": policy.Tools["node"].Major, "goMajor": policy.Tools["go"].Major,
		"minimumReleaseAgeDays": policy.MinimumAge,
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}
