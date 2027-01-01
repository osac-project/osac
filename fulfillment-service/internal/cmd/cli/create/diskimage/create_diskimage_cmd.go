/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package diskimage

import (
	"fmt"
	"strings"

	"buf.build/go/protovalidate"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/fieldutil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/metautil"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var sourceTypeMap = map[string]publicv1.SourceType{
	"registry": publicv1.SourceType_SOURCE_TYPE_REGISTRY,
	"http-url": publicv1.SourceType_SOURCE_TYPE_HTTP_URL,
}

var firstBootFormatMap = map[string]publicv1.DiskImageFirstBootFormat{
	"cloud-config": publicv1.DiskImageFirstBootFormat_DISK_IMAGE_FIRST_BOOT_FORMAT_CLOUD_CONFIG,
	"ignition":     publicv1.DiskImageFirstBootFormat_DISK_IMAGE_FIRST_BOOT_FORMAT_IGNITION,
}

var guestOsFamilyMap = map[string]publicv1.GuestOSFamily{
	"linux":   publicv1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
	"windows": publicv1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS,
}

var architectureMap = map[string]publicv1.Architecture{
	"amd64": publicv1.Architecture_ARCHITECTURE_AMD64,
	"arm64": publicv1.Architecture_ARCHITECTURE_ARM64,
	"s390x": publicv1.Architecture_ARCHITECTURE_S390X,
}

// Cmd creates the command to create a disk image.
func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "diskimage",
		Aliases:               []string{string(proto.MessageName((*publicv1.DiskImage)(nil)))},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVar(
		&runner.name,
		"name",
		"",
		nameFlagHelp,
	)
	flags.StringVar(
		&runner.sourceType,
		"source-type",
		"registry",
		sourceTypeFlagHelp,
	)
	flags.StringVar(
		&runner.sourceRef,
		"source-ref",
		"",
		sourceRefFlagHelp,
	)
	flags.StringVar(
		&runner.sha256Digest,
		"sha256-digest",
		"",
		sha256DigestFlagHelp,
	)
	flags.StringVar(&runner.firstBootFormat, "first-boot-format", "", firstBootFormatFlagHelp)
	flags.StringVar(&runner.firstBootVersion, "first-boot-version", "", firstBootVersionFlagHelp)
	flags.StringVar(
		&runner.guestOsFamily,
		"guest-os-family",
		"linux",
		guestOsFamilyFlagHelp,
	)
	flags.StringArrayVar(
		&runner.architecture,
		"architecture",
		nil,
		architectureFlagHelp,
	)
	flags.BoolVar(
		&runner.uefiSecureBootCompatible,
		"uefi-secure-boot-compatible",
		false,
		uefiSecureBootCompatibleFlagHelp,
	)
	flags.Int32Var(
		&runner.minimumBootVolumeSizeGiB,
		"minimum-boot-volume-size-gib",
		0,
		minimumBootVolumeSizeFlagHelp,
	)
	return result
}

type runnerContext struct {
	console                  *terminal.Console
	name                     string
	sourceType               string
	sourceRef                string
	sha256Digest             string
	firstBootFormat          string
	firstBootVersion         string
	guestOsFamily            string
	architecture             []string
	uefiSecureBootCompatible bool
	minimumBootVolumeSizeGiB int32
}

func (c *runnerContext) firstBoot(cmd *cobra.Command) (*publicv1.DiskImageFirstBoot, error) {
	if !cmd.Flags().Changed("first-boot-format") && !cmd.Flags().Changed("first-boot-version") {
		return nil, nil
	}
	format, err := fieldutil.ParseEnum(c.firstBootFormat, firstBootFormatMap, "first-boot-format")
	if err != nil {
		return nil, err
	}
	declaration := publicv1.DiskImageFirstBoot_builder{Format: format}.Build()
	if cmd.Flags().Changed("first-boot-version") {
		declaration.SetVersion(c.firstBootVersion)
	}
	return declaration, protovalidate.Validate(declaration)
}

func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()

	c.console = terminal.ConsoleFromContext(ctx)

	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	if c.name == "" {
		return fmt.Errorf("name is required")
	}
	if c.sourceRef == "" {
		return fmt.Errorf("source-ref is required")
	}
	if len(c.architecture) == 0 {
		return fmt.Errorf("at least one --architecture is required")
	}

	sourceType, err := fieldutil.ParseEnum(c.sourceType, sourceTypeMap, "source-type")
	if err != nil {
		return err
	}
	if strings.TrimSpace(c.sha256Digest) == "" {
		if cmd.Flags().Changed("sha256-digest") {
			return fmt.Errorf("--sha256-digest must not be empty")
		}
		if sourceType == publicv1.SourceType_SOURCE_TYPE_HTTP_URL {
			return fmt.Errorf("--sha256-digest is required for http-url images")
		}
	}
	firstBoot, err := c.firstBoot(cmd)
	if err != nil {
		return err
	}
	guestOsFamily, err := fieldutil.ParseEnum(c.guestOsFamily, guestOsFamilyMap, "guest-os-family")
	if err != nil {
		return err
	}
	architectures := make([]publicv1.Architecture, len(c.architecture))
	for i, a := range c.architecture {
		arch, err := fieldutil.ParseEnum(a, architectureMap, "architecture")
		if err != nil {
			return err
		}
		architectures[i] = arch
	}

	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	client := publicv1.NewDiskImagesClient(conn)

	spec := publicv1.DiskImageSpec_builder{
		FirstBoot:     firstBoot,
		SourceType:    sourceType,
		SourceRef:     c.sourceRef,
		GuestOsFamily: guestOsFamily,
		Architecture:  architectures,
	}
	if cmd.Flags().Changed("sha256-digest") {
		spec.Sha256Digest = new(c.sha256Digest)
	}
	if cmd.Flags().Changed("uefi-secure-boot-compatible") {
		spec.UefiSecureBootCompatible = new(c.uefiSecureBootCompatible)
	}
	if cmd.Flags().Changed("minimum-boot-volume-size-gib") {
		spec.MinimumBootVolumeSizeGib = new(c.minimumBootVolumeSizeGiB)
	}

	diskImage := publicv1.DiskImage_builder{
		Id:       c.name,
		Metadata: metautil.ForCreate(ctx, c.name).Build(),
		Spec:     spec.Build(),
	}.Build()

	response, err := client.Create(ctx, publicv1.DiskImagesCreateRequest_builder{
		Object: diskImage,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create disk image: %w", err)
	}

	c.console.Infof(ctx, "Created disk image '%s'.\n", response.GetObject().GetId())

	return nil
}

const shortHelp = `Create a disk image`

const longHelp = `
Create a disk image.

A disk image records an OCI registry artifact or an HTTP(S) URL together with its guest OS family,
supported architectures, and lifecycle state.

To create a disk image:

{{ bt 3 }}shell
{{ binary }} create diskimage --name fedora-41 --source-ref quay.io/containerdisks/fedora:41 --architecture amd64
{{ bt 3 }}

To create a multi-architecture image:

{{ bt 3 }}shell
{{ binary }} create diskimage --name fedora-41 --source-ref quay.io/containerdisks/fedora:41 --architecture amd64 --architecture arm64
{{ bt 3 }}

To create a Windows image:

{{ bt 3 }}shell
{{ binary }} create diskimage --name windows-2022 --source-ref quay.io/containerdisks/windows:2022 --guest-os-family windows --architecture amd64
{{ bt 3 }}
`

const nameFlagHelp = `
_NAME_ - Name of the disk image. Must be a unique, human-readable identifier
(e.g., {{ bt }}fedora-41{{ bt }}).
`

const firstBootFormatFlagHelp = `
_FORMAT_ - Guest first-boot language. Accepts {{ bt }}cloud-config{{ bt }} or {{ bt }}ignition{{ bt }}.
Omit to pass user data through unchanged.
`

const firstBootVersionFlagHelp = `
_VERSION_ - Required for Ignition. Accepts {{ bt }}3.4.0{{ bt }} or {{ bt }}3.5.0{{ bt }}.
Omit for cloud-config.
`

const sourceTypeFlagHelp = `
_SOURCE_TYPE_ - Type of the disk image source. Accepts {{ bt }}registry{{ bt }}
or {{ bt }}http-url{{ bt }}. Defaults to {{ bt }}registry{{ bt }}.
`

const sourceRefFlagHelp = `
_SOURCE_REF_ - Reference to an OCI artifact or an HTTP(S) URL, according to the source type.
`

const sha256DigestFlagHelp = `
_SHA256_DIGEST_ - SHA-256 digest of the image contents as 64 hexadecimal characters.
Required for {{ bt }}http-url{{ bt }} sources. Immutable after creation.
`

const guestOsFamilyFlagHelp = `
_GUEST_OS_FAMILY_ - Guest operating system family. Valid values: {{ bt }}linux{{ bt }},
{{ bt }}windows{{ bt }}. Defaults to {{ bt }}linux{{ bt }}.
`

const architectureFlagHelp = `
_ARCHITECTURE_ - CPU architecture supported by this disk image. Repeatable. Valid values:
{{ bt }}amd64{{ bt }}, {{ bt }}arm64{{ bt }}, {{ bt }}s390x{{ bt }}.
`

const uefiSecureBootCompatibleFlagHelp = `
_[BOOLEAN]_ - Whether this disk image is compatible with UEFI Secure Boot. When omitted no
declaration is created and the image is interpreted as incompatible.
`

const minimumBootVolumeSizeFlagHelp = `
_INTEGER_ - Optional minimum boot-volume size in GiB. Must be positive and is immutable after creation.
`
