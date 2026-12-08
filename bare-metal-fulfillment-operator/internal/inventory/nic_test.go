/*
Copyright 2026.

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

package inventory

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestHostNICsFromMACs(t *testing.T) {
	got := HostNICsFromMACs([]string{"AA:BB:CC:DD:EE:01", "ff:00:11:22:33:44"})
	want := []HostNIC{
		{MAC: "aa:bb:cc:dd:ee:01"},
		{MAC: "ff:00:11:22:33:44"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("HostNICsFromMACs() = %#v, want %#v", got, want)
	}
}

func TestBuildHostNICs(t *testing.T) {
	t.Run("returns NICs when data exists", func(t *testing.T) {
		got, err := BuildHostNICs("host-1", []string{"AA:BB:CC:DD:EE:01"}, ErrNICInventoryUnavailable)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("BuildHostNICs() = %#v, want %#v", got, want)
		}
	})

	t.Run("returns the requested error when data is empty", func(t *testing.T) {
		_, err := BuildHostNICs("host-1", nil, ErrNICInventoryUnavailable)
		if !errors.Is(err, ErrNICInventoryUnavailable) {
			t.Fatalf("expected ErrNICInventoryUnavailable, got %v", err)
		}
		if want := fmt.Sprintf(noNICInventoryMessage, "host-1"); !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not contain %q", err, want)
		}
	})

	t.Run("allows a non-fatal empty result", func(t *testing.T) {
		_, err := BuildHostNICs("host-1", nil, ErrNICDiscoveryUnsupported)
		if !errors.Is(err, ErrNICDiscoveryUnsupported) {
			t.Fatalf("expected ErrNICDiscoveryUnsupported, got %v", err)
		}
	})
}
