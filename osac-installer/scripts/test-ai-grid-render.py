"""Exercise the OSAC UI chart's built-in AI Grid cutover and isolation."""
import subprocess
import unittest
from pathlib import Path

import yaml


CHART = Path(__file__).resolve().parents[2] / "osac-ui/charts/ui"
BASE = (
    "helm", "template", "osac", str(CHART), "--namespace", "osac",
    "--set", "api.fulfillment.certs.caBundle.configMap=ca-bundle",
    "--set", "auth.certs.caBundle.configMap=ca-bundle",
    "--set", "auth.oidcIssuerURL=https://sso.example.test/realms/osac",
    "--set", "images.ui=example.test/osac-ui:under-test",
)
ENABLED = (
    "--set", "aiGrid.enabled=true",
    "--set", "aiGrid.backend.clusterWrites=true",
    "--set", "aiGrid.backend.git.url=https://example.test/org/catalog.git",
)


def render(*args):
    result = subprocess.run([*BASE, *args], check=True, capture_output=True, text=True)
    return {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(result.stdout) if doc
    }


def containers(deployment):
    return {c["name"]: c for c in deployment["spec"]["template"]["spec"]["containers"]}


class AIGridRenderTest(unittest.TestCase):
    def test_disabled_preserves_legacy_plugin(self):
        docs = render("--set", "plugins[0].id=ai-grid-provider-console",
                      "--set", "plugins[0].url=https://plugin.example.test")
        self.assertNotIn(("Deployment", "osac-ai-grid"), docs)
        self.assertIn(("ConfigMap", "osac-ui-plugins"), docs)
        route = docs["Route", "osac-ui"]["metadata"]
        self.assertNotIn("haproxy.router.openshift.io/timeout", route.get("annotations", {}))
        ui = containers(docs["Deployment", "osac-ui"])["osac-ui"]
        self.assertNotIn("AI_GRID_RELAY_URL", {entry["name"] for entry in ui["env"]})

    def test_enabled_keeps_backend_behind_the_relay(self):
        docs = render(*ENABLED,
                      "--set", "plugins[0].id=independent",
                      "--set", "plugins[0].url=https://plugin.example.test")
        ui = containers(docs["Deployment", "osac-ui"])["osac-ui"]
        provider = docs["Deployment", "osac-ai-grid"]
        relay = containers(provider)["relay"]
        backend = containers(provider)["provider-backend"]
        self.assertEqual(relay["image"], ui["image"])
        self.assertEqual(relay["command"], ["/usr/local/bin/ai-grid-relay"])
        self.assertEqual(provider["spec"]["template"]["spec"]["serviceAccountName"], "osac-ai-grid")
        self.assertEqual(relay["readinessProbe"]["httpGet"]["scheme"], "HTTPS")
        self.assertEqual(backend["args"], [
            "--listen-address=127.0.0.1:9090", "--http-listen-address=127.0.0.1:8081",
        ])
        self.assertEqual({p["targetPort"] for p in docs["Service", "osac-ai-grid"]["spec"]["ports"]}, {"https"})
        self.assertNotIn(("Route", "osac-ai-grid"), docs)
        route = docs["Route", "osac-ui"]["metadata"]
        self.assertEqual(route["annotations"]["haproxy.router.openshift.io/timeout"], "70s")
        self.assertTrue(any(m["name"] == "catalog-token" for m in backend["volumeMounts"]))
        self.assertFalse(any(m["name"] == "catalog-token" for m in relay["volumeMounts"]))
        self.assertIn(("ValidatingAdmissionPolicyBinding", "osac-ai-grid"), docs)
        self.assertIn(("ConfigMap", "osac-ui-plugins"), docs)

    def test_enabled_rejects_legacy_plugin(self):
        result = subprocess.run(
            [*BASE, *ENABLED,
             "--set", "plugins[0].id=ai-grid-provider-console",
             "--set", "plugins[0].url=https://plugin.example.test"],
            capture_output=True, text=True, check=False,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("remove the legacy ai-grid-provider-console plugin", result.stderr)


if __name__ == "__main__":
    unittest.main()
