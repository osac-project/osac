"""Record sanitized terminal write failures for the NetApp integration runner."""

import os

from ansible.plugins.strategy.linear import StrategyModule as LinearStrategy
from ansible.utils.display import Display

from ansible_collections.osac.templates.plugins.filter.netapp_tbc_status import (
    write_error_status,
)


_ROLE = "osac.templates.netapp_storage"
_WRITE_TASKS = {
    f"{_ROLE} : Create the TridentBackendConfig for dispatched backend": (
        "create/apply",
        "apply",
    ),
    f"{_ROLE} : Update the TridentBackendConfig for dispatched backend": (
        "update/patch",
        "patch",
    ),
}
_EXHAUSTED = f"{_ROLE} : Fail when the TridentBackendConfig could not be written"
_PLAY_NAMES = frozenset(
    "ONTAP Storage Provider - " + name
    for name in (
        "Ensure storage classes",
        "Ensure keeps pools across calls with different tiers",
        "Ensure fails fast on Failed TBC",
        "Shared-TBC ensure_storage_class with Bound customer TBC",
        "Shared-TBC NotFound TBC creates no StorageClass",
        "Shared-TBC fail-fast on visible Failed customer TBC",
    )
)
_REASONS = frozenset(
    {
        "AlreadyExists",
        "BadRequest",
        "Conflict",
        "Expired",
        "Forbidden",
        "Gone",
        "InternalError",
        "Invalid",
        "MethodNotAllowed",
        "NotAcceptable",
        "NotFound",
        "RequestEntityTooLarge",
        "ServerTimeout",
        "ServiceUnavailable",
        "StoreReadError",
        "Timeout",
        "TooManyRequests",
        "Unauthorized",
        "UnsupportedMediaType",
    }
)
_UNAVAILABLE = "unavailable"


class StrategyModule(LinearStrategy):
    def run(self, iterator, play_context):
        self._diagnostics_path = os.environ.get("OSAC_NETAPP_TBC_DIAGNOSTICS")
        self._last_write = {}
        return super().run(iterator, play_context)

    def _process_pending_results(self, iterator, one_pass=False, max_passes=None):
        # Linear strategy returns the final failed_when decision and the original
        # result. Its callbacks still get the standard no_log-censored copies.
        results = super()._process_pending_results(
            iterator, one_pass=one_pass, max_passes=max_passes
        )
        if not self._diagnostics_path:
            return results

        play_name = iterator._play.get_name()
        case = play_name if play_name in _PLAY_NAMES else _UNAVAILABLE
        for result in results:
            task = result._task
            name = task.get_name()
            host = result._host.name
            if (
                task.action == "kubernetes.core.k8s"
                and name in _WRITE_TASKS
                and not result.is_skipped()
            ):
                operation, wrapper = _WRITE_TASKS[name]
                # The included task inherits the current loop item from its
                # parent. Ansible can enqueue all five includes before any write.
                index = task.get_vars().get("_tbc_write_attempt")
                attempt = (
                    index + 1
                    if type(index) is int and index in range(5)
                    else _UNAVAILABLE
                )
                code, reason = write_error_status(result._result.get("msg"), wrapper)
                self._last_write[host] = (
                    operation,
                    attempt,
                    code or _UNAVAILABLE,
                    reason if reason in _REASONS else _UNAVAILABLE,
                )
                if result.is_failed() or result.is_unreachable():
                    self._report(case, self._last_write.pop(host))
            elif task.action == "ansible.builtin.fail" and name == _EXHAUSTED:
                write = self._last_write.pop(host, (_UNAVAILABLE,) * 4)
                if result.is_failed():
                    self._report(case, write)
        return results

    def _report(self, case, write):
        operation, attempt, code, reason = write
        try:
            with open(self._diagnostics_path, "a", encoding="utf-8") as output:
                output.write(
                    f"NetApp TBC write failed (test case={case}, operation={operation}, "
                    f"attempt={attempt}, HTTP status={code}, Kubernetes reason={reason})\n"
                )
        except OSError:
            Display().warning("Could not record NetApp TBC write diagnostics")
