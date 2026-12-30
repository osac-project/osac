# Build and publish targets for the conformance suite image, matching the
# image-build/image-push contract every component uses in
# .github/workflows/osac-build-and-publish.yaml's build matrix.

IMG ?=
VERSION ?=

.PHONY: image-build image-push

image-build:
	test -n "$(VERSION)"
	test -n "$(IMG)"
	podman build --build-arg OSAC_RELEASE=$(VERSION) -f Containerfile -t $(IMG) ../..
	podman run --rm --pull=never --network=none $(IMG) --help
	podman run --rm --pull=never --network=none --entrypoint ip $(IMG) -V
	podman run --rm --pull=never --network=none --entrypoint ssh $(IMG) -V
	podman run --rm --pull=never --network=none --entrypoint /bin/sh $(IMG) -ec 'touch /results/.smoke'
	podman image inspect --format '{{index .Config.Labels "org.osac.conformance.release"}}' $(IMG) | grep -Fx "$(VERSION)"

image-push:
	podman push --digestfile image.digest $(IMG)
