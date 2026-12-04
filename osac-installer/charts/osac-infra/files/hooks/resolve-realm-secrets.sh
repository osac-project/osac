#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=ensure-aap-reader-secret.sh
source "$(dirname "${BASH_SOURCE[0]}")/ensure-aap-reader-secret.sh"

NAMESPACE="${KEYCLOAK_NAMESPACE:-keycloak}"
SECRET_NAME="keycloak-client-secrets"
RAW_REALM="${REALM_RAW_PATH:-/realm-raw/realm.json}"
RESOLVED_REALM="${REALM_OUTPUT_PATH:-/realm/realm.json}"

echo "Resolving Keycloak realm secrets..."

if ! oc get secret "${SECRET_NAME}" -n "${NAMESPACE}"; then
    echo "Generating Keycloak client secrets..."
    oc create secret generic "${SECRET_NAME}" -n "${NAMESPACE}" \
        --from-literal=osac-controller="$(openssl rand -base64 18)" \
        --from-literal=osac-aap-secret-reader="$(openssl rand -base64 18)" \
        --from-literal=osac-admin="$(openssl rand -base64 18)" \
        --from-literal=osac-csi-driver="$(openssl rand -base64 18)" \
        --from-literal=osac-ui-backend="$(openssl rand -base64 18)" \
        --from-literal=osac-mcp-exchange="$(openssl rand -base64 18)" \
        --from-literal=osac-hub-oauth="$(openssl rand -base64 18)" \
        --from-literal=osac-maas="$(openssl rand -base64 18)"
else
    # Upgrade path: add osac-csi-driver key if the Secret exists but predates
    # this client (i.e. was created before OSAC-4261).
    if ! oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-csi-driver}' | grep -q .; then
        echo "Patching ${SECRET_NAME} to add osac-csi-driver key..."
        CSI_DRIVER_NEW=$(openssl rand -base64 18)
        oc patch secret "${SECRET_NAME}" -n "${NAMESPACE}" \
            -p "{\"data\":{\"osac-csi-driver\":\"$(printf '%s' "${CSI_DRIVER_NEW}" | base64 -w0)\"}}"
    fi
    # Upgrade path: add osac-ui-backend key if the Secret predates this client.
    if ! oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-ui-backend}' | grep -q .; then
        echo "Patching ${SECRET_NAME} to add osac-ui-backend key..."
        UI_BACKEND_NEW=$(openssl rand -base64 18)
        oc patch secret "${SECRET_NAME}" -n "${NAMESPACE}" \
            -p "{\"data\":{\"osac-ui-backend\":\"$(printf '%s' "${UI_BACKEND_NEW}" | base64 -w0)\"}}"
    fi
    if ! oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-mcp-exchange}' | grep -q .; then
        echo "Patching ${SECRET_NAME} to add osac-mcp-exchange key..."
        MCP_EXCHANGE_NEW=$(openssl rand -base64 18)
        oc patch secret "${SECRET_NAME}" -n "${NAMESPACE}" \
            -p "{\"data\":{\"osac-mcp-exchange\":\"$(printf '%s' "${MCP_EXCHANGE_NEW}" | base64 -w0)\"}}"
    fi
    # Upgrade path: add osac-hub-oauth key if the Secret predates this client
    # (OSAC-8563, hub OAuth federation relying party).
    if ! oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-hub-oauth}' | grep -q .; then
        echo "Patching ${SECRET_NAME} to add osac-hub-oauth key..."
        HUB_OAUTH_NEW=$(openssl rand -base64 18)
        oc patch secret "${SECRET_NAME}" -n "${NAMESPACE}" \
            -p "{\"data\":{\"osac-hub-oauth\":\"$(printf '%s' "${HUB_OAUTH_NEW}" | base64 -w0)\"}}"
    fi
    # Upgrade path: add osac-maas key if the Secret predates this client
    # (OSAC-8563, MaaS tenant client in the osac realm).
    if ! oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-maas}' | grep -q .; then
        echo "Patching ${SECRET_NAME} to add osac-maas key..."
        MAAS_NEW=$(openssl rand -base64 18)
        oc patch secret "${SECRET_NAME}" -n "${NAMESPACE}" \
            -p "{\"data\":{\"osac-maas\":\"$(printf '%s' "${MAAS_NEW}" | base64 -w0)\"}}"
    fi
fi

AAP_READER_SECRET=$(ensure_aap_reader_secret "${NAMESPACE}")
[[ -n "${AAP_READER_SECRET}" ]] || { echo "ERROR: ${SECRET_NAME} missing osac-aap-secret-reader key" >&2; exit 1; }
CONTROLLER_SECRET=$(oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-controller}' | base64 -d)
ADMIN_SECRET=$(oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-admin}' | base64 -d)
CSI_DRIVER_SECRET=$(oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-csi-driver}' | base64 -d)
UI_BACKEND_SECRET=$(oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-ui-backend}' | base64 -d)
HUB_OAUTH_SECRET=$(oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-hub-oauth}' | base64 -d)
MAAS_SECRET=$(oc get secret "${SECRET_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.osac-maas}' | base64 -d)

[[ -n "${CONTROLLER_SECRET}" ]] || { echo "ERROR: ${SECRET_NAME} missing osac-controller key" >&2; exit 1; }
[[ -n "${ADMIN_SECRET}" ]] || { echo "ERROR: ${SECRET_NAME} missing osac-admin key" >&2; exit 1; }
[[ -n "${CSI_DRIVER_SECRET}" ]] || { echo "ERROR: ${SECRET_NAME} missing osac-csi-driver key" >&2; exit 1; }
[[ -n "${UI_BACKEND_SECRET}" ]] || { echo "ERROR: ${SECRET_NAME} missing osac-ui-backend key" >&2; exit 1; }
[[ -n "${HUB_OAUTH_SECRET}" ]] || { echo "ERROR: ${SECRET_NAME} missing osac-hub-oauth key" >&2; exit 1; }
[[ -n "${MAAS_SECRET}" ]] || { echo "ERROR: ${SECRET_NAME} missing osac-maas key" >&2; exit 1; }

REALM_ADMIN_USERNAME="${REALM_ADMIN_USERNAME:-admin}"
REALM_ADMIN_PASSWORD="${REALM_ADMIN_PASSWORD:?REALM_ADMIN_PASSWORD must be set}"

# OSAC-3884: the osac-ui client's rootUrl/redirectUris/webOrigins must be
# absolute and match the browser-facing UI URL. Keycloak does not resolve a
# relative redirectUri (e.g. "/*") against the Route hostname, so an absolute
# callback from the UI is rejected with "Invalid parameter: redirect_uri".
# The value comes from .Values.keycloak.uiUrl via the initContainer's env.
OSAC_UI_URL="${OSAC_UI_URL:?OSAC_UI_URL must be set (Helm value keycloak.uiUrl)}"
OSAC_UI_URL="${OSAC_UI_URL%/}"
# Restricted to scheme://host[:port]: anything outside this charset would
# either need JSON escaping before landing in realm.json, or silently produce
# a redirectUri Keycloak will not match.
# The rejected value is deliberately not echoed: it is unvalidated at this
# point, so a path or query string on it could carry a token into the pod log.
[[ "${OSAC_UI_URL}" =~ ^https?://[A-Za-z0-9._-]+(:[0-9]+)?$ ]] || {
    echo "ERROR: OSAC_UI_URL must be an absolute scheme://host[:port] URL with no path; check the keycloak.uiUrl Helm value" >&2
    exit 1
}
# Over plain HTTP the authorization code travels back to the UI unencrypted, so
# http:// is accepted only for the local-development hosts documented on
# .Values.keycloak.uiUrl (the kind dev-full UI is http://ui.osac.localhost:8080).
if [[ "${OSAC_UI_URL}" == http://* ]]; then
    OSAC_UI_HOST="${OSAC_UI_URL#http://}"
    OSAC_UI_HOST="${OSAC_UI_HOST%%:*}"
    case "${OSAC_UI_HOST}" in
        localhost | *.localhost | 127.0.0.1) ;;
        *)
            echo "ERROR: OSAC_UI_URL must use https:// for '${OSAC_UI_HOST}'; http:// is allowed only for local development (localhost, *.localhost, 127.0.0.1)" >&2
            exit 1
            ;;
    esac
fi

# REALM_ADMIN_USERNAME/PASSWORD are user-supplied Helm values (unlike the
# auto-generated base64 client secrets above) substituted into JSON string
# values, so each needs two escaping passes: first full JSON string escaping
# (via python3's json.dumps, so control characters like tabs/newlines are
# handled correctly, not just backslash/quote) since the raw value lands
# inside a JSON string, then sed replacement-escaping (backslash, ampersand,
# and the s### delimiter) so sed doesn't reinterpret characters introduced
# by the JSON escaping.
json_escape_string() {
    python3 -c "import json,sys; print(json.dumps(sys.argv[1])[1:-1])" "$1"
}

escape_sed_replacement() {
    printf '%s' "$1" | sed -e 's/[\&#]/\\&/g'
}

# OSAC-8563: hub OpenShift OAuth servers federated to this realm register a
# relying-party OAuthClient whose callback lands back on the hub
# (https://oauth-openshift.apps.<hub>/oauth2callback/<idp>). The
# openshift-oauth-osac realm client accepts exactly those callbacks, so the
# list comes from the keycloak.hubOAuth.callbackUrls Helm value (comma-
# separated here). Each entry must be an absolute https URL; anything else
# would produce a redirectUri Keycloak will not match.
HUB_OAUTH_CALLBACK_URLS="${OSAC_HUB_OAUTH_CALLBACK_URLS:-}"
HUB_REDIRECT_URIS='[]'
if [[ -n "${HUB_OAUTH_CALLBACK_URLS}" ]]; then
    IFS=',' read -ra HUB_CALLBACK_LIST <<< "${HUB_OAUTH_CALLBACK_URLS}"
    for cb in "${HUB_CALLBACK_LIST[@]}"; do
        cb="${cb## }"; cb="${cb%% }"
        [[ -z "${cb}" ]] && continue
        [[ "${cb}" =~ ^https://[A-Za-z0-9._:-]+/oauth2callback/[A-Za-z0-9._-]+$ ]] || {
            echo "ERROR: hub OAuth callback '${cb}' must be an absolute https://oauth-openshift.apps.<hub>/oauth2callback/<idp> URL; check the keycloak.hubOAuth.callbackUrls Helm value" >&2
            exit 1
        }
    done
    HUB_REDIRECT_URIS=$(python3 -c 'import json,sys; print(json.dumps([u.strip() for u in sys.argv[1].split(",") if u.strip()]))' "${HUB_OAUTH_CALLBACK_URLS}")
fi

# OSAC-8563: the maas-osac client serves a MaaS tenant federated to this
# realm. Its web origin and OAuth callback derive from the browser-facing
# MaaS URL (keycloak.maas.url). The loopback callback stays for the MaaS
# CLI. Same URL rules as OSAC_UI_URL above.
OSAC_MAAS_URL="${OSAC_MAAS_URL:-}"
MAAS_REDIRECT_URIS='["http://127.0.0.1:9876/callback"]'
MAAS_WEB_ORIGINS='[]'
if [[ -n "${OSAC_MAAS_URL}" ]]; then
    OSAC_MAAS_URL="${OSAC_MAAS_URL%/}"
    [[ "${OSAC_MAAS_URL}" =~ ^https?://[A-Za-z0-9._-]+(:[0-9]+)?$ ]] || {
        echo "ERROR: OSAC_MAAS_URL must be an absolute scheme://host[:port] URL with no path; check the keycloak.maas.url Helm value" >&2
        exit 1
    }
    if [[ "${OSAC_MAAS_URL}" == http://* ]]; then
        MAAS_HOST="${OSAC_MAAS_URL#http://}"; MAAS_HOST="${MAAS_HOST%%:*}"
        case "${MAAS_HOST}" in
            localhost | *.localhost | 127.0.0.1) ;;
            *)
                echo "ERROR: OSAC_MAAS_URL must use https:// for '${MAAS_HOST}'; http:// is allowed only for local development" >&2
                exit 1
                ;;
        esac
    fi
    MAAS_REDIRECT_URIS=$(python3 -c 'import json,sys; print(json.dumps(["http://127.0.0.1:9876/callback", sys.argv[1] + "/oauth2/callback"]))' "${OSAC_MAAS_URL}")
    MAAS_WEB_ORIGINS=$(python3 -c 'import json,sys; print(json.dumps([sys.argv[1]]))' "${OSAC_MAAS_URL}")
fi

sed \
    -e "s#__OSAC_CONTROLLER_CLIENT_SECRET__#${CONTROLLER_SECRET}#" \
    -e "s#__OSAC_AAP_SECRET_READER_CLIENT_SECRET__#$(escape_sed_replacement "$(json_escape_string "${AAP_READER_SECRET}")")#" \
    -e "s#__OSAC_ADMIN_CLIENT_SECRET__#${ADMIN_SECRET}#" \
    -e "s#__OSAC_CSI_DRIVER_CLIENT_SECRET__#${CSI_DRIVER_SECRET}#" \
    -e "s#__OSAC_UI_BACKEND_CLIENT_SECRET__#${UI_BACKEND_SECRET}#" \
    -e "s#__OSAC_HUB_OAUTH_CLIENT_SECRET__#${HUB_OAUTH_SECRET}#" \
    -e "s#__OSAC_MAAS_CLIENT_SECRET__#${MAAS_SECRET}#" \
    -e "s#\"__OSAC_HUB_OAUTH_REDIRECT_URIS__\"#$(escape_sed_replacement "${HUB_REDIRECT_URIS}")#" \
    -e "s#\"__OSAC_MAAS_REDIRECT_URIS__\"#$(escape_sed_replacement "${MAAS_REDIRECT_URIS}")#" \
    -e "s#\"__OSAC_MAAS_WEB_ORIGINS__\"#$(escape_sed_replacement "${MAAS_WEB_ORIGINS}")#" \
    -e "s#__OSAC_REALM_ADMIN_USERNAME__#$(escape_sed_replacement "$(json_escape_string "${REALM_ADMIN_USERNAME}")")#" \
    -e "s#__OSAC_REALM_ADMIN_PASSWORD__#$(escape_sed_replacement "$(json_escape_string "${REALM_ADMIN_PASSWORD}")")#" \
    -e "s#__OSAC_UI_URL__#$(escape_sed_replacement "${OSAC_UI_URL}")#g" \
    "${RAW_REALM}" > "${RESOLVED_REALM}"

# OSAC-8563: the maas-osac client's org_id and hardcoded groups mappers are
# tenant stamping that only makes sense when a MaaS tenant is actually wired
# up (keycloak.maas.orgId / keycloak.maas.group). When the values are unset
# the mappers are removed from the resolved realm so stock installs get a
# clean client; when set, the claim values are filled in here (the groups
# claim is a JSON array, matching the lab realm it was ported from).
OSAC_MAAS_ORG_ID="${OSAC_MAAS_ORG_ID:-}"
OSAC_MAAS_GROUP="${OSAC_MAAS_GROUP:-}"
python3 - "${RESOLVED_REALM}" "${OSAC_MAAS_ORG_ID}" "${OSAC_MAAS_GROUP}" <<'PY'
import json
import sys

path, org_id, group = sys.argv[1], sys.argv[2], sys.argv[3]
with open(path) as f:
    realm = json.load(f)

client = next(c for c in realm["clients"] if c["clientId"] == "maas-osac")
keep = []
for mapper in client.get("protocolMappers", []):
    if mapper["name"] == "org_id":
        if org_id:
            mapper["config"]["claim.value"] = org_id
            keep.append(mapper)
    elif mapper["name"] == "groups" and mapper["protocolMapper"] == "oidc-hardcoded-claim-mapper":
        if group:
            mapper["config"]["claim.value"] = json.dumps([group])
            keep.append(mapper)
    else:
        keep.append(mapper)
client["protocolMappers"] = keep

with open(path, "w") as f:
    json.dump(realm, f, indent=2)
    f.write("\n")
PY

echo "Realm secrets resolved -> ${RESOLVED_REALM}"
