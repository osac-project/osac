// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package awx

import (
	"os/exec"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// redactLog passes text through the filter that CI and the AWX bootstrap Job use for repeated logs.
func redactLog(text string) string {
	GinkgoHelper()

	command := exec.CommandContext(GinkgoT().Context(), "bash", "../../charts/bootstrap/files/redact-log.sh")
	command.Stdin = strings.NewReader(text)
	output, err := command.Output()
	Expect(err).NotTo(HaveOccurred())

	return string(output)
}

var _ = Describe("log redaction", func() {
	DescribeTable("drops planted values",
		func(text string) {
			Expect(redactLog(text + "\n")).NotTo(ContainSubstring("PLANTED"))
		},
		Entry("URL password", "fatal: https://bob:PLANTED@github.com/x"),
		Entry("URL password with separators", "fatal: https://bob:PLANTED/a@PLANTED@github.com/x"),
		Entry("URL query", "fatal: https://h/o?sig=PLANTED&X-Amz-Signature=PLANTED"),
		Entry("bare query", "X-Amz-Credential=PLANTED&X-Amz-Signature=PLANTED"),
		Entry("bare signature", "X-Amz-Signature=PLANTED&a=b"),
		Entry("Bearer", "error: Bearer PLANTED"),
		Entry("Basic", "error: Basic PLANTED=="),
		Entry("quoted Bearer", `error: bearer "PLANTED"`),
		Entry("Bearer on the next line", "error: Bearer\nPLANTED"),
		Entry("header", "X-Api-Key: PLANTED"),
		Entry("cookie", "Set-Cookie: session=PLANTED; Path=/"),
		Entry("apikey", "apikey=<PLANTED>"),
		Entry("access key", "accessKey=PLANTED"),
		Entry("AWS key", "AWS_ACCESS_KEY_ID=PLANTED"),
		Entry("short password keys", "PASS=PLANTED"),
		Entry("pwd", "pwd=PLANTED"),
		Entry("quoted pass", `{"pass": "PLANTED"}`),
		Entry("numbered password", "password1=PLANTED"),
		Entry("password in prose", "the password is PLANTED"),
		Entry("passphrase", "passphrase: PLANTED PLANTED"),
		Entry("flag", "git --password PLANTED"),
		Entry("Docker config", `{".dockerconfigjson": "PLANTED"}`),
		Entry("escaped JSON", `{\"token\":\"PLANTED\"}`),
		Entry("doubly escaped JSON", `{\\\"client_secret\\\": \\\"PLANTED\\\"}`),
		Entry("single-quoted dictionary", `{'token': 'PLANTED'}`),
		Entry("value on the next line", "token:\nPLANTED"),
		Entry("block value", "client_secret: |\n  PLANTED\n  PLANTED"),
		Entry("JWT", "error: eyJhbGciOi.PLANTED.PLANTED"),
		Entry("GitHub token", "error: ghp_PLANTED"),
		Entry("Vault token", "error: hvs.PLANTED"),
		Entry("private key", "x\n-----BEGIN KEY-----\nPLANTED\nPLANTED\n-----END KEY-----"),
		Entry("named private key", "private_key:\n-----BEGIN KEY-----\nPLANTED\nPLANTED\n-----END KEY-----"),
		Entry("cut private key", "-----BEGIN KEY-----\nPLANTED\nPLANTED"),
		Entry("escaped private key", `{"k": "-----BEGIN KEY-----\nPLANTED\n-----END KEY-----"}`),
	)

	DescribeTable("keeps ordinary failures",
		func(text string) {
			Expect(redactLog(text + "\n")).To(Equal(text + "\n"))
		},
		Entry("Git", "fatal: unable to access 'https://github.com/osac-project/osac.git/': port 443"),
		Entry("image pull", `Failed to pull image "docker.io/redis:7": 429 Too Many Requests`),
		Entry("missing Secret", `secret "trust-manager-tls" not found`),
		Entry("Helm", "Error: context deadline exceeded"),
	)
})
