# Mirroring BMaaS images

BMaaS uses the `bare-metal-fulfillment-operator` (BMF) image. The BMF operator
uses Metal3 management for every BMaaS inventory backend (`metal3`, `netbox`,
or `bcm`), so the hub OCP release payload must include the Metal3 and Ironic
images. BMaaS does not use the assisted installer or MCE images; those belong
to CaaS cluster installation.

## Prerequisites

- BMaaS enabled in the OSAC values: `global.services.bmaas.enabled: true`.
- The selected BMaaS inventory backend recorded: `bmf.metal3.enabled`,
  `bmf.netbox.enabled`, or `bmf.bcm.enabled`.
- The hub OCP release mirrored with the running release and architecture.

## Image inventory

Add the BMF image to the single `additionalImages` list when BMaaS is enabled:

```yaml
additionalImages:
  - name: ghcr.io/osac-project/bare-metal-fulfillment-operator:0.6.0
```

The BMF image is also listed in the
[core-components guide](mirroring-core-components.md). Do not create a separate
ImageSetConfiguration or mirror run for BMaaS.

## Verify

- Confirm the BMF image is present at its direct mirror reference using the
  same mirror-read procedure as the shared Core images; see the
  [mirror handoff checklist](README.md#mirror-handoff-checklist).
- Confirm the hub release payload's Metal3 and Ironic images are present in
  the mirror. This applies to every BMaaS inventory backend, including BCM.
- If the hub release was mirrored by another mechanism, confirm its payload
  contains those images before handoff.

## Known limitations

BMaaS runtime provisioning and acceptance are covered by the disconnected
installation guide, not this mirroring guide.
