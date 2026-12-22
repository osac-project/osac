/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package deployed

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// No global integration Tool is imported: its setup mutates identities and defaults.
type settings struct {
	Kubeconfig       string `json:"kubeconfig"`
	Context          string `json:"context"`
	Namespace        string `json:"namespace"`
	Deployment       string `json:"deployment"`
	Container        string `json:"container"`
	ServiceAccount   string `json:"serviceAccount"`
	APIAddress       string `json:"apiAddress"`
	APIHost          string `json:"apiHost"`
	CACert           string `json:"caCert"`
	InsecureTLS      bool   `json:"insecureTLS"`
	TokenFile        string `json:"tokenFile"`
	CredentialsFile  string `json:"credentialsFile"`
	IssuerURL        string `json:"issuerURL"`
	Observer         string `json:"observer"`
	Tenant           string `json:"tenant"`
	Project          string `json:"project"`
	SpecFile         string `json:"specFile"`
	StorageTier      string `json:"storageTier"`
	BootSizeGiB      int64  `json:"bootSizeGiB"`
	JournalDirectory string `json:"journalDirectory"`
}

func loadSettings(path string) (settings, error) {
	var config settings
	data, err := os.ReadFile(path)
	if err != nil {
		return config, errors.New("cannot read explicit registration-hold settings")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF {
		return settings{}, errors.New("invalid registration-hold settings")
	}
	if config.Kubeconfig == "" || config.Context == "" || config.Namespace == "" || config.Deployment == "" ||
		config.Container == "" || config.ServiceAccount == "" || config.APIAddress == "" ||
		(config.TokenFile == "") == (config.CredentialsFile == "") || (config.CredentialsFile != "" && config.IssuerURL == "") ||
		config.Observer == "" || config.Tenant == "" || config.SpecFile == "" || config.StorageTier == "" || config.BootSizeGiB <= 0 ||
		!filepath.IsAbs(config.JournalDirectory) {
		return settings{}, errors.New("registration-hold settings require explicit target, observer, VM prerequisites and journal directory")
	}
	authPath := config.TokenFile
	if config.CredentialsFile != "" {
		authPath = config.CredentialsFile
	}
	for _, path := range []string{config.JournalDirectory, authPath} {
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm()&0077 != 0 || info.Mode()&os.ModeSymlink != 0 ||
			(path == config.JournalDirectory && !info.IsDir()) || (path == authPath && !info.Mode().IsRegular()) {
			return settings{}, errors.New("observer token and journal directory must be private, nonsymlink paths")
		}
	}
	return config, nil
}

func writeCheckpoint(path string, value any) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".checkpoint-*")
	if err != nil {
		return errors.New("cannot create private deployed-test checkpoint")
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(value)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil || os.Rename(file.Name(), path) != nil {
		return errors.New("cannot persist deployed-test checkpoint")
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return errors.New("cannot open deployed-test journal directory")
	}
	defer directory.Close()
	if directory.Sync() != nil {
		return errors.New("cannot sync deployed-test journal directory")
	}
	return nil
}
