BIND9_BIN ?= named

.PHONY: test-unit
test-unit:
	GOWORK=off go test -count=1 ./...

# Live contract checks: require a real named, run uncached and verbose,
# verify the required live tests ran and preserve the go test exit status.
.PHONY: test-bind
test-bind:
	@if ! command -v $(BIND9_BIN) >/dev/null 2>&1 && [ ! -x "$(BIND9_BIN)" ]; then \
		echo "test-bind: named binary '$(BIND9_BIN)' not found." >&2; \
		echo "test-bind: install BIND9 (macOS: brew install bind, Fedora/RHEL: dnf install bind)," >&2; \
		echo "test-bind: or set BIND9_BIN=/path/to/named." >&2; \
		exit 1; \
	fi
	@log=.test-bind.log; rm -f $$log; \
	GOWORK=off go test -tags=bindlive -count=1 -v ./... > $$log 2>&1; \
	status=$$?; \
	cat $$log; \
	missing=""; \
	for t in TestIsolatedServers TestZoneAccess TestSignedExchange TestControllerPass TestWithdrawalFirst TestRejectedStates; do \
		grep -q "^--- PASS: $$t " $$log || missing="$$missing $$t"; \
	done; \
	rm -f $$log; \
	if [ -n "$$missing" ]; then \
		echo "test-bind: required live tests did not run or did not pass:$$missing" >&2; \
		exit 1; \
	fi; \
	exit $$status
