# Category F: Mirroring CaaS Images

## WIP / TBF

CaaS cluster installation is not covered by the current Doc 1 baseline. This
page records the CaaS boundary and the image families that a future CaaS
mirroring section will own. It does not add CaaS images to the Core, VMaaS, or
BMaaS inventories.

## Scope

CaaS uses the multicluster engine (MCE) or RHACM (ACM) operator and the
assisted installer. The selected MCE/ACM catalog includes the
assisted-installer images used to install clusters. Those images are
CaaS-only; they are not part of the BMaaS Metal3/Ironic inventory.

## Image inventory (TBF)

The CaaS inventory will be defined with the CaaS installation guide. It is
expected to include:

- the selected MCE or RHACM (ACM) operator package;
- the assisted-installer images used by the selected MCE/ACM version, to be
  confirmed with the CaaS working group;
- any CaaS-specific cluster installation artifacts.

Do not add these images to the BMaaS inventory or to the Core and VMaaS lists.

## Execution steps (TBF)

CaaS mirror commands and handoff checks will be added with the CaaS
installation guide. Until then, CaaS is out of scope for the Doc 1 handoff and
its acceptance gate.

## Known Gaps / Limitations

1. **CaaS inventory and procedure TBF** — The operator package, assisted
   installer images, and handoff checks require review from the CaaS working
   group before this category can leave WIP.
