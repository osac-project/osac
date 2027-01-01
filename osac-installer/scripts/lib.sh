#!/usr/bin/env bash

# Sourced by other scripts, all of which already set this themselves before
# sourcing -- set here too so a function like resolve_line_version() still
# fails loudly instead of silently continuing on an internal error if this
# is ever sourced by a script that forgot to.
set -euo pipefail

# Keep Kind's automatic export and failure cleanup separate from the caller's config.
create_kind_cluster() (
    local cli="$1" name="$2" config="$3" directory
    directory=$(mktemp -d "${TMPDIR:-/tmp}/osac-kind-create-XXXXXX") || return 1
    trap 'rm -rf -- "${directory}"' EXIT
    local -a args=(create cluster --name "${name}" --config "${config}" --wait 60s
        --kubeconfig "${directory}/config")
    if [[ -n "${KIND_NODE_IMAGE:-}" ]]; then
        args+=(--image "${KIND_NODE_IMAGE}")
    fi
    "${cli}" "${args[@]}"
)

# Prepare only a verified local Linux engine host; never persist sysctl changes.
ensure_inotify_instances() {
    local floor=512
    local instances_file="${_INOTIFY_INSTANCES_FILE:-/proc/sys/fs/inotify/max_user_instances}"

    if [[ "$(uname -s)" != "Linux" ]]; then
        echo "ERROR: inotify tuning requires a native Linux host." >&2
        echo "Ensure fs.inotify.max_user_instances >= ${floor} on" >&2
        echo "the actual Linux engine host before creating Kind" >&2
        echo "clusters.  Temporary: sudo sysctl -w" >&2
        echo "fs.inotify.max_user_instances=${floor}" >&2
        return 1
    fi

    if [[ -n "${CONTAINER_HOST:-}" && "${CONTAINER_HOST}" != unix://* ]]; then
        echo "ERROR: CONTAINER_HOST indicates a remote" >&2
        echo "container engine.  Local sysctl cannot tune" >&2
        echo "the engine host.  Ensure" >&2
        echo "fs.inotify.max_user_instances >= ${floor}" >&2
        echo "on the actual engine host." >&2
        return 1
    fi
    if [[ -n "${DOCKER_HOST:-}" && "${DOCKER_HOST}" != unix://* ]]; then
        echo "ERROR: DOCKER_HOST indicates a remote" >&2
        echo "container engine.  Local sysctl cannot tune" >&2
        echo "the engine host.  Ensure" >&2
        echo "fs.inotify.max_user_instances >= ${floor}" >&2
        echo "on the actual engine host." >&2
        return 1
    fi
    if [[ -n "${CONTAINER_CONNECTION:-}" ]]; then
        echo "ERROR: a named Podman connection is active" >&2
        echo "(CONTAINER_CONNECTION).  Cannot verify the" >&2
        echo "local inotify setting applies to the engine" >&2
        echo "host.  Ensure" >&2
        echo "fs.inotify.max_user_instances >= ${floor}" >&2
        echo "on the actual engine host." >&2
        return 1
    fi
    if [[ -n "${DOCKER_CONTEXT:-}" ]]; then
        echo "ERROR: a named Docker context is active" >&2
        echo "(DOCKER_CONTEXT).  Cannot verify the local" >&2
        echo "inotify setting applies to the engine host." >&2
        echo "Ensure fs.inotify.max_user_instances >=" >&2
        echo "${floor} on the actual engine host." >&2
        return 1
    fi

    local provider="${1:-${_INOTIFY_PROVIDER:-${KIND_EXPERIMENTAL_PROVIDER:-}}}"
    if [[ -z "${provider}" ]]; then
        if command -v podman >/dev/null 2>&1; then
            provider=podman
        else
            provider=docker
        fi
    fi
    case "${provider}" in
        docker|podman) ;;
        *)
            echo "ERROR: unsupported inotify provider; use docker or podman." >&2
            return 1
            ;;
    esac
    if [[ "${provider}" == docker ]]; then
        local docker_context
        if ! docker_context=$(docker context show 2>/dev/null); then
            echo "ERROR: cannot determine the active Docker context." >&2
            echo "Prepare the actual Linux engine host manually." >&2
            return 1
        fi
        if [[ "${docker_context}" != default ]]; then
            echo "ERROR: a non-default Docker context is active." >&2
            echo "Cannot verify the local inotify setting applies" >&2
            echo "to the engine host. Ensure" >&2
            echo "fs.inotify.max_user_instances >= ${floor}" >&2
            echo "on the actual engine host." >&2
            return 1
        fi
    else
        local podman_remote podman_uri
        if ! podman_remote=$(podman info --format '{{.Host.ServiceIsRemote}}' 2>/dev/null); then
            echo "ERROR: cannot determine Podman transport; prepare the engine host manually." >&2
            return 1
        fi
        case "${podman_remote}" in
            false) ;;
            true)
                podman_uri="${CONTAINER_HOST:-}"
                if [[ -z "${podman_uri}" ]]; then
                    if ! podman_uri=$(podman system connection list --format \
                        '{{range .}}{{if .Default}}{{.URI}}{{end}}{{end}}' 2>/dev/null); then
                        echo "ERROR: cannot resolve Podman connection; prepare the engine host manually." >&2
                        return 1
                    fi
                fi
                if [[ "${podman_uri}" != unix:///* || "${podman_uri}" == *$'\n'* ]]; then
                    echo "ERROR: Podman transport is non-local or unresolved." >&2
                    echo "Prepare inotify on the actual Linux engine host manually." >&2
                    return 1
                fi
                ;;
            *)
                echo "ERROR: unsupported Podman transport metadata; prepare the engine host manually." >&2
                return 1
                ;;
        esac
    fi

    if [[ ! -f "${instances_file}" ]]; then
        echo "ERROR: ${instances_file} not found — cannot" >&2
        echo "verify inotify capacity." >&2
        return 1
    fi

    local current
    if ! current=$(cat "${instances_file}" 2>/dev/null) || \
       [[ ! "${current}" =~ ^[0-9]+$ ]]; then
        echo "ERROR: could not read a numeric value from" >&2
        echo "${instances_file}." >&2
        return 1
    fi

    if (( 10#${current} >= floor )); then
        echo "ensure_inotify_instances: current ${current}" >&2
        echo ">= ${floor}, no change needed" >&2
        return 0
    fi

    echo "ensure_inotify_instances: current ${current}" >&2
    echo "< ${floor}, raising to ${floor}" >&2

    local diagnostic write_failed=false use_sudo=false
    if [[ "$(id -u)" == "0" ]]; then
        diagnostic=$(LC_ALL=C sysctl -w "fs.inotify.max_user_instances=${floor}" \
             2>&1 >/dev/null) || write_failed=true
    else
        use_sudo=true
        diagnostic=$(LC_ALL=C sudo -n sysctl -w \
             "fs.inotify.max_user_instances=${floor}" \
             2>&1 >/dev/null) || write_failed=true
    fi
    if [[ "${write_failed}" == true ]]; then
        local normalized category="write command failed"
        normalized=$(printf '%s' "${diagnostic}" | LC_ALL=C tr '[:upper:]' '[:lower:]')
        if [[ "${use_sudo}" == true && "${normalized}" == *"sudo: a password is required"* ]]; then
            category="passwordless sudo required; prepare the host manually if not authorized"
        elif [[ "${use_sudo}" == true && "${normalized}" == *"unable to initialize policy plugin"* ]]; then
            category="sudo policy plugin failure"
        elif [[ "${use_sudo}" == true && "${normalized}" == *"sudo:"* && \
            ( "${normalized}" == *"not allowed"* || "${normalized}" == *"authentication fail"* ) ]]; then
            category="sudo authorization denied"
        else
            case "${normalized}" in
                *"read-only file system"*) category="read-only filesystem" ;;
                *"invalid argument"*) category="invalid argument" ;;
                *"permission denied"*) category="permission denied" ;;
            esac
        fi
        echo "ERROR: inotify write failed: ${category}." >&2
        return 1
    fi

    local verified
    if ! verified=$(cat "${instances_file}" 2>/dev/null) || \
       [[ ! "${verified}" =~ ^[0-9]+$ ]]; then
        echo "ERROR: could not verify" >&2
        echo "fs.inotify.max_user_instances after write." >&2
        return 1
    fi
    if (( 10#${verified} < floor )); then
        echo "ERROR: fs.inotify.max_user_instances is" >&2
        echo "${verified} after write, expected" >&2
        echo ">= ${floor}." >&2
        return 1
    fi

    echo "ensure_inotify_instances: verified ${verified}" >&2
    echo ">= ${floor}" >&2
    return 0
}

ensure_podman_pid_limits() {
    local cluster="$1" kind_command="$2" podman_command="$3" nodes node limit
    local limit_pattern='^(-1|0|[1-9][0-9]*)$'
    if ! nodes=$("${kind_command}" get nodes --name "${cluster}") || [[ -z "${nodes}" ]]; then
        echo "ERROR: Could not list Podman Kind nodes for '${cluster}'; check the selected connection." >&2
        return 1
    fi
    while IFS= read -r node; do
        [[ -n "${node}" ]] || continue
        if ! limit=$("${podman_command}" inspect --format '{{.HostConfig.PidsLimit}}' "${node}") ||
           [[ ! "${limit}" =~ ${limit_pattern} ]]; then
            echo "ERROR: Could not inspect configured Podman PID limit for '${node}'; check the selected connection." >&2
            return 1
        fi
        if [[ "${limit}" != -1 && "${limit}" != 0 ]] && (( limit < 65536 )); then
            if ! "${podman_command}" update --pids-limit 65536 "${node}"; then
                echo "ERROR: Could not raise Podman PID limit for '${node}' from ${limit} to 65536; check runtime permissions." >&2
                return 1
            fi
            if ! limit=$("${podman_command}" inspect --format '{{.HostConfig.PidsLimit}}' "${node}") ||
               [[ ! "${limit}" =~ ${limit_pattern} ]] ||
               { [[ "${limit}" != -1 && "${limit}" != 0 ]] && (( limit < 65536 )); }; then
                echo "ERROR: Podman PID limit verification failed for '${node}' (reported '${limit}'); expected at least 65536 or unlimited." >&2
                return 1
            fi
        fi
    done <<< "${nodes}"
}

# Validate the Kubernetes Secret metadata.name and data key used for the
# remote-cluster kubeconfig before either value reaches a command or manifest.
validate_remote_kubeconfig_secret() {
    local secret_name="$1"
    local secret_key="$2"
    local secret_name_pattern='^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$'
    local LC_ALL=C

    if (( ${#secret_name} > 253 )) || \
        [[ ! "${secret_name}" =~ ${secret_name_pattern} ]]; then
        echo "ERROR: REMOTE_KUBECONFIG_SECRET_NAME must be a DNS subdomain of at most 253 characters" >&2
        return 2
    fi

    if (( ${#secret_key} == 0 || ${#secret_key} > 253 )) || \
        [[ ! "${secret_key}" =~ ^[-._a-zA-Z0-9]+$ || "${secret_key}" == "." || "${secret_key}" == ..* ]]; then
        echo "ERROR: REMOTE_KUBECONFIG_SECRET_KEY must be a valid Secret data key of at most 253 characters" >&2
        return 2
    fi

    return 0
}

# Validate the target namespace before NS is interpolated into any later
# recipe command text. The value reaches this validator through the
# exported environment (never through Make expansion into command text),
# so it cannot break out of this quoting either; once it passes, every
# later $(NS) interpolation is known to carry namespace-safe characters.
# The value itself is deliberately not echoed back: a rejected name could
# carry control characters that corrupt the log.
validate_namespace() {
    local ns="$1"
    local namespace_pattern='^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'
    local LC_ALL=C

    if (( ${#ns} == 0 || ${#ns} > 63 )) || \
        [[ ! "${ns}" =~ ${namespace_pattern} ]]; then
        echo "ERROR: NS must be a valid namespace name: a lowercase DNS label of at most 63 characters (a-z, 0-9, and '-', starting and ending with a-z or 0-9)." >&2
        return 1
    fi

    return 0
}

# Helm treats "--set-file name=-" as stdin, and the gate and install-infra
# render the same argument more than once. A single stream is consumed by the
# first render, so every later render would see an empty caPem and could drop
# the OIDC IdP trust Secret. The same holds for any single-read source: a
# process substitution (/dev/fd/N), a FIFO, or /dev/stdin on a pipe. Reject
# those before the first render; a regular file stays reusable, and the render
# itself validates that it can be read. A path that does not exist yet (or a
# URL) is left to the render, so URL inputs keep working. The value is not
# echoed, so a rejected input cannot reach the log.
validate_oidc_idp_ca_file() {
    local ca_file="$1"

    if [ "${ca_file}" = '-' ] \
        || { [ -e "${ca_file}" ] && [ ! -f "${ca_file}" ]; }; then
        echo "ERROR: OIDC_IDP_CA_FILE must be a regular file path, not '-' (stdin) or a pipe, FIFO, or process substitution: every render applies the same --set-file argument, so the first render would consume the stream and later ones would see an empty caPem." >&2
        return 1
    fi

    return 0
}

# Split a caller-supplied argument string into argv words the way a POSIX
# shell would, without evaluating it. Whitespace separates words; single
# quotes, double quotes, and backslashes group and escape characters; word
# expansions, command substitution, and globs stay literal data. Recipes
# call this once per invocation and expand the global ARGV array quoted, so
# a value such as `--set-string k="two words"` reaches Helm as one argument
# instead of losing its quotes to word splitting and arriving as
# `k="two` plus a stray positional `words"`.
#
# Reject EXTRA_HELM_ARGS flags that assign the gatewayapi subtree or
# its parents as a whole object (--set-json
# 'service.ingress.gatewayapi={...}', 'service.ingress={...}' or
# 'service={...}'). Those apply after the installer's driver arguments
# and can silently enable shared mode, bypassing the fail-closed
# private-class gate. Runs on the split_argv result: the caller values
# are data, never evaluated as shell code. Unrelated sub-keys
# (service.enabled=false) and unrelated global.* settings stay allowed;
# global.gatewayapi and its descendants are rejected below. The driver
# itself is installer-owned: service.ingress.driver outright, and a
# global.ingressDriver value that differs from INGRESS_DRIVER.
reject_gatewayapi_object_assign() {
    local arg kind assignments next i j key segment value path
    for i in "${!ARGV[@]}"; do
        arg="${ARGV[$i]}"
        # Both spellings reach Helm: --set=key=value and --set key=value.
        # --set-json carries one JSON value; the others accept
        # comma-separated assignments, with backslash pairing as in
        # Helm's --set parser (\, is a literal comma, \\ a literal
        # backslash).
        case "${arg}" in
            --set=*|--set-string=*|--set-json=*|--set-file=*|--set-literal=*)
                kind="${arg%%=*}"
                # Strip through the FIRST equals: the flag names carry no
                # '=', so what remains is the full key=value (or JSON)
                # text. Leaving a stray '=' would yield an empty key.
                assignments="${arg#*=}"
                ;;
            --set|--set-string|--set-json|--set-file|--set-literal)
                kind="${arg}"
                next=$((i + 1))
                [[ ${next} -lt ${#ARGV[@]} ]] || continue
                assignments="${ARGV[$next]}"
                ;;
            *)
                continue
                ;;
        esac
        if [[ "${kind}" == "--set-json" || "${kind}" == "--set-literal" ]]; then
            # One key, one value, no comma splitting: --set-json takes a
            # JSON document and --set-literal takes the whole suffix after
            # the first '=' as a literal value (commas included).
            set -- "${assignments}"
        else
            # Split on commas with Helm's backslash pairing: a backslash
            # run of odd length before a comma escapes it (one
            # assignment, literal comma); an even-length run is pairs of
            # literal backslashes, so the comma still separates
            # assignments. Empty segments (from a trailing or doubled
            # comma) are skipped below.
            local parts=() seg="" k c run
            assignments="${assignments},"
            for ((k = 0; k < ${#assignments}; k++)); do
                c="${assignments:k:1}"
                if [[ "${c}" == "\\" ]]; then
                    run=1
                    while [[ "${assignments:k+run:1}" == "\\" ]]; do
                        run=$((run + 1))
                    done
                    if ((run % 2 == 1)) \
                       && [[ "${assignments:k+run:1}" == "," ]]; then
                        # Odd run: the last backslash escapes the comma,
                        # keeping everything in the current assignment.
                        seg+="${assignments:k:run}"
                        k=$((k + run))
                    else
                        seg+="${assignments:k:run}"
                        k=$((k + run - 1))
                    fi
                elif [[ "${c}" == "," ]]; then
                    parts+=("${seg}")
                    seg=""
                else
                    seg+="${c}"
                fi
            done
            set -- "${parts[@]}"
        fi
        for j in "${@}"; do
            segment="${j}"
            key="${segment%%=*}"
            # Helm unescapes backslash sequences in --set keys, so a
            # literal backslash defeats substring checks on raw text:
            # normalize before matching (gatewayapi\.internalSharedIngress
            # must land on the same rule as gatewayapi.internalSharedIngress).
            key="${key//\\/}"
            case "${key}" in
                # The ingress driver selects the topology; the Makefile
                # literal check misses escaped keys, so reject it here
                # (after the normalization above).
                service.ingress.driver)
                    echo "ERROR: EXTRA_HELM_ARGS cannot assign ${key} (including escaped keys): set the ingress driver with INGRESS_DRIVER" >&2
                    return 1
                    ;;
                # The global mirror feeds the hook and AAP dial-URL
                # template, so an EXTRA value that differs from the
                # rendered driver dials a topology the chart did not
                # render. Empty matches the chart's envoy default,
                # which the metering integration targets rely on.
                global.ingressDriver)
                    value="${segment#*=}"
                    if [[ "${kind}" == "--set-file" ]]; then
                        # Helm loads the file's contents as the value,
                        # so compare those, not the path. An unreadable
                        # file cannot be verified and is rejected.
                        path="${value}"
                        if [[ ! -r "${path}" ]]; then
                            echo "ERROR: EXTRA_HELM_ARGS --set-file ${key}: cannot read ${path}; the global driver mirror must match INGRESS_DRIVER" >&2
                            return 1
                        fi
                        IFS= read -r -d '' value < "${path}" || true
                    else
                        # --set-json wraps the value in double quotes;
                        # --set strips them in its own parser.
                        value="${value#\"}"
                        value="${value%\"}"
                    fi
                    if [[ "${value:-envoy}" != "${INGRESS_DRIVER:-envoy}" ]]; then
                        echo "ERROR: EXTRA_HELM_ARGS cannot assign ${key}=${value}: the global driver mirror must match INGRESS_DRIVER" >&2
                        return 1
                    fi
                    ;;
                # The installer owns the whole gatewayapi subtree: assigning
                # any of these objects or their subkeys through
                # EXTRA_HELM_ARGS applies after the driver arguments and
                # silently flips the split/shared selection or identity.
                service|service.ingress|service.ingress.gatewayapi|service.ingress.gatewayapi.*)
                    echo "ERROR: EXTRA_HELM_ARGS cannot assign ${key} (including --set-json and escaped keys): use INTERNAL_SHARED_INGRESS / INTERNAL_GATEWAY_CLASS_NAME and the gateway identity variables" >&2
                    return 1
                    ;;
                # The global.gatewayapi mirror must stay in lockstep with
                # the service subtree; overriding only one side splits the
                # callers (public dial) from the rendered Gateway.
                global.gatewayapi|global.gatewayapi.*)
                    echo "ERROR: EXTRA_HELM_ARGS cannot assign ${key}: the global gatewayapi mirror is owned by the installer (GATEWAY_NAME/GATEWAY_NAMESPACE/GATEWAY_CLASS_NAME/INTERNAL_*); the service-side selector must stay in lockstep" >&2
                    return 1
                    ;;
            esac
        done
    done
    return 0
}

# Usage: split_argv NAME STRING
# NAME labels the variable in diagnostics. Only the quote shape is
# reported: the value itself may carry caller data.
split_argv() {
    local name="$1" input="$2"
    local word='' have_word=0 quote='' ch nxt i n
    n=${#input}
    ARGV=()
    for ((i = 0; i < n; i++)); do
        ch=${input:i:1}
        nxt=''
        if ((i + 1 < n)); then
            nxt=${input:i+1:1}
        fi
        if [[ -n ${quote} ]]; then
            if [[ ${ch} == "${quote}" ]]; then
                quote=''
            elif [[ ${quote} == '"' && ${ch} == '\' ]]; then
                # Inside double quotes a backslash only escapes what the
                # shell treats as special there; any other backslash is
                # literal.
                case ${nxt} in
                    '$'|'`'|'"'|'\')
                        word+=${nxt}
                        i=$((i + 1))
                        ;;
                    $'\n')
                        i=$((i + 1))
                        ;;
                    *)
                        word+='\'
                        ;;
                esac
            else
                word+=${ch}
            fi
            have_word=1
            continue
        fi
        case ${ch} in
            ' '|$'\t'|$'\n')
                if ((have_word)); then
                    ARGV+=("${word}")
                    word=''
                    have_word=0
                fi
                ;;
            "'"|'"')
                quote=${ch}
                have_word=1
                ;;
            '\')
                if [[ -n ${nxt} ]]; then
                    i=$((i + 1))
                    # A backslash-newline is removed before tokenization, so
                    # it must not start a word; every other escaped character
                    # is part of the current word.
                    if [[ ${nxt} != $'\n' ]]; then
                        word+=${nxt}
                        have_word=1
                    fi
                else
                    word+='\'
                    have_word=1
                fi
                ;;
            *)
                word+=${ch}
                have_word=1
                ;;
        esac
    done
    if [[ -n ${quote} ]]; then
        echo "ERROR: ${name} has an unterminated quote; pair every quote or escape it." >&2
        return 1
    fi
    if ((have_word)); then
        ARGV+=("${word}")
    fi
    return 0
}

# Render the osac chart offline for the input-validation gate, bridging the
# NetBox lookup branch. helm template cannot see cluster Secrets (lookup
# returns nil offline), so a profile relying on the install-time
# netbox-token-seed hook to create the token Secret fails the render with a
# specific "tokenValue is required" error. Only that failure is retried with
# a render-only placeholder token (never passed to an installation). Two
# bridges exist, and each is legitimate only under a verified condition:
#
# Seeded (netbox_seed_check, same shell, exported NETBOX_TOKEN_SEEDED=1):
# the seed hook creates the token Secret during install-infra, before
# install-osac renders. The bridge holds only when the seed hook's Secret
# identity -- name, namespace, and key, recorded by netbox_seed_check from
# the rendered hook -- matches the Secret the osac chart reads: a caller
# override that diverges (for example bmf.netbox.tokenSecretKey) would
# pass a bridged render yet fail the real install only after
# install-infra changed the cluster. A mismatch is still accepted when the
# diverging Secret already exists with the required key: `helm upgrade`
# then reads that Secret through lookup, so the install succeeds even
# though the seeded one goes unused.
#
# Pre-existing (not seeded): the token Secret can already exist in the
# cluster -- created by a prior install or an operator -- and helm upgrade
# reads it through lookup at install time even though helm template
# cannot. netbox_existing_secret_matches verifies the Secret the osac
# chart reads, with its key, through a read-only cluster lookup; a missing
# Secret or key stays a real input error that fails the gate.
#
# Every other failure -- including a caller-supplied non-empty token that
# violates the schema, however it was supplied (--set, --set-string, or a
# values file) -- aborts with safe diagnostics, so the gate validates the
# caller's actual merged value whenever one exists, never a placeholder
# masking it. An explicitly empty caller token (--set-string
# bmf.netbox.tokenValue=) means the same as none: the chart needs a value
# only when the Secret is absent, and the install-time lookup finds the
# seeded or pre-existing one. The placeholder must therefore also be
# applied with --set-string, because Helm merges --set-string after --set
# regardless of argument order; a --set placeholder would be overridden
# by the caller's empty value, the retry would fail the same way, and the
# gate would reject a valid install.
#
# Usage: render_osac_chart_offline PLACEHOLDER_TOKEN RELEASE CHART [HELM_ARGS...]
render_osac_chart_offline() {
    local placeholder_token="$1"
    shift
    local err bridged bridged_err_file differing
    if err=$(helm template "$@" 2>&1 >/dev/null); then
        return 0
    fi
    case "${err}" in
        *"netbox.tokenValue is required when Secret"*)
            bridged_err_file=$(mktemp)
            if ! bridged=$(helm template "$@" \
                --set-string "bmf.netbox.tokenValue=${placeholder_token}" \
                2>"${bridged_err_file}"); then
                offline_render_error "$(cat "${bridged_err_file}")"
                rm -f "${bridged_err_file}"
                return 1
            fi
            rm -f "${bridged_err_file}"
            if [ "${NETBOX_TOKEN_SEEDED:-0}" = "1" ]; then
                if differing=$(netbox_seed_identity_differing "${bridged}" \
                    "${placeholder_token}") && [ -z "${differing}" ]; then
                    return 0
                fi
                # A caller override can point the osac chart at a different
                # token Secret while the infra hook seeds its own. When that
                # Secret already exists with the required key, helm upgrade
                # reads it through lookup and the install succeeds, so the
                # pre-existing Secret is the second legitimate source.
                if netbox_existing_secret_matches "${bridged}" \
                    "${placeholder_token}"; then
                    return 0
                fi
                netbox_seed_identity_matches "${bridged}" \
                    "${placeholder_token}"
                return
            fi
            if ! netbox_existing_secret_matches "${bridged}" \
                "${placeholder_token}"; then
                echo "ERROR: netbox.tokenValue is required when the NetBox token Secret is neither seeded by the infra hook nor present in the cluster; no cluster changes were made. Supply bmf.netbox.tokenValue, pre-create the Secret the osac chart reads (bmf.secrets.netboxToken, bmf.netbox.tokenSecretKey), or install the netbox profile's infra release first. The Secret name and key are deliberately not printed: they are customer-supplied identifiers that can carry internal hostnames." >&2
                return 1
            fi
            return 0
            ;;
    esac
    offline_render_error "${err}"
    return 1
}

# Dotted paths of the values-schema maps whose entry names come from the
# caller: JSON-schema objects that validate their unknown keys, so Helm
# echoes such a key in a schema error path (a serviceMonitor label that
# is a hostname, for example). A failure under one of these maps reports only
# the map root. The validation diagnostics tests derive the same set from
# every charts/*/values.schema.json and from the schemas vendored in the
# dependency archives, and fail when this list and the schemas drift, so a
# new open map cannot start printing caller-supplied keys unnoticed. A root
# from a dependency chart is relative to that subchart's values, because Helm
# validates and reports that chart's schema on its own. A map that accepts
# any additional property (`"additionalProperties": true`) is deliberately
# absent: it validates no unknown key, so no key can reach a path through it.
_LIB_OPEN_SCHEMA_MAPS=(
    # netbox (an osac-infra dependency): its pepper version keys reach the
    # subchart-relative path of a schema failure.
    apiTokenPeppers
    aap.instanceGroups.networkFulfillment.config
    aap.instanceGroups.networkFulfillment.secret
    bmf.nico.machinePoolSelector
    # Spoke platform collection maps: the entry keys are administrator-set
    # role names and trusted cluster UUIDs, which reach the failure path.
    global.observability.acm.collection.clusterIDs
    global.observability.acm.collection.platformProfiles
    metering.prometheusRule.labels
    metering.serviceMonitor.labels
    operator.fabricDomainInventory
    operator.networkManagers.fabricManagers
    operator.networkManagers.k8sManagers
    operator.stall.workersJoiningByInstanceType
    operator.vendorControllers
    preflight.skip
)

# Constraints the installer's own schemas add, so a rejected value names the
# rule it broke and not only the field. Helm's wording is suppressed wholesale
# because some versions echo the rejected value, and a bare field path would
# leave the caller to guess which constraint applies. Only these rules are
# listed: each text is static and value-free, and the schemas' ordinary
# constraints (type, pattern, other maxima) keep the generic message. Helm
# releases spell a path dotted or slash-separated, so the lookup normalizes
# to the dotted form. A path under a list carries its entry index, which is
# a position and not caller data: that rule is listed once for the field, the
# lookup strips the index to match it, and the printed path keeps it. Keep in
# step with the schemas and the input-validation tests.
#
# A path alone cannot say which constraint failed on it -- the same field
# can fail its type or its minimum -- so each text names the complete static
# requirement, and holds for every failure the field can produce. The
# numeric fields are integers with minimum 0, so a string value (for
# example from --set-string) and a negative number report the same accurate
# text. The two object-level entries carry their type requirement for the
# same reason: an integer there fails the object type check, not the rule
# named after it.
_LIB_SCHEMA_CONSTRAINTS=(
    "aap.aap.instance|must be an object; unknown keys are not allowed; each image and version must be set as a pair"
    "aap.bootstrap.backoffLimit|must be an integer greater than or equal to 0"
    "bundledVault.podSecurityContext.runAsUser|must be an integer greater than or equal to 0"
    "bundledVault.podSecurityContext.runAsGroup|must be an integer greater than or equal to 0"
    "bundledVault.podSecurityContext.fsGroup|must be an integer greater than or equal to 0"
    "bundledVault.podSecurityContext|must be an object; runAsUser must not be 0 when runAsNonRoot is true"
    "global.fulfillmentTrust|must be an object; unknown keys are not allowed"
    "metering.readers.name|must be a string; must be a lowercase DNS name of at most 253 characters"
)

# Render a chart offline and report only value-free diagnostics on failure.
# The arguments pass through to helm template unchanged, so every gate keeps
# its own release name, values files, and --set inputs. Helm echoes the
# offending value in some schema errors (Helm 3.22 and later print it for
# pattern failures) and in template fail/required messages, so the raw
# diagnostics never reach the terminal or the collected CI logs.
# Usage: render_chart_offline [HELM_ARGS...]
render_chart_offline() {
    local err
    if err=$(helm template "$@" 2>&1 >/dev/null); then
        return 0
    fi
    offline_render_error "${err}"
    return 1
}

offline_render_error() {
    echo "ERROR: offline chart rendering failed; check chart dependencies, values schema and template requirements. Helm diagnostics are suppressed because they may contain sensitive input values." >&2
    case "$1" in
        *bmf.netbox.tokenValue*"Invalid type"*|*/bmf/netbox/tokenValue*"got number, want string"*)
            echo "bmf.netbox.tokenValue: Invalid type; expected string" >&2 ;;
        # The reader template identifies a rejected entry by its index and
        # never by its name, so these texts stay value-free too. Keep the
        # integer index: with several readers, the rule alone does not say
        # which entry failed. As with EVPN below, echo only the fixed
        # phrase, so caller text on the same error line cannot reach the
        # output.
        *"duplicate metering reader"*)
            echo "duplicate metering reader: each reader name must be unique" >&2 ;;
        *"is a KafkaUser OSAC owns"*|*"uses the reserved osac- or osac. name prefix"*)
            printf '%s\n' "$1" | LC_ALL=C awk '
                !seen && /^Error: / {
                    seen = 1
                    if (match($0, /metering reader at index [0-9]+ (is a KafkaUser OSAC owns|uses the reserved osac- or osac\. name prefix)/))
                        print substr($0, RSTART, RLENGTH)
                }' >&2 ;;
        # The AAP chart's NETRIS rules name the rejected field and its
        # constraint and never the value, so these arms echo fixed text:
        # the schema path plus the chart-authored phrase.
        *"NETRIS_CONTROLLER_URL must be an https:// URL"*)
            echo "instanceGroups.networkFulfillment.config.NETRIS_CONTROLLER_URL must be an https:// URL" >&2 ;;
        *'NETRIS_VALIDATE_CERTS must be "true" or "false"'*)
            echo 'instanceGroups.networkFulfillment.config.NETRIS_VALIDATE_CERTS must be "true" or "false"' >&2 ;;
        *"NETRIS_CA_CONFIGMAP must be a ConfigMap name"*)
            echo "instanceGroups.networkFulfillment.config.NETRIS_CA_CONFIGMAP must be a ConfigMap name" >&2 ;;
        # The EVPN checks name the rejected entry by node and uplink
        # index and never by its node name, interface name, or addresses,
        # so their fail text is chart-authored and value-free. Echo only
        # the matched phrase, so caller text on the same error line cannot
        # reach the output. The phrase set below is the chart's fixed
        # message list; a wildcard span between fixed words would echo any
        # words a caller placed there, such as a --set-file path fragment.
        *"evpn.nodes: "*|*"evpn.secondaryVtepCIDR: needs "*|*"evpn.secondaryVtepCIDR: must differ "*)
            printf '%s\n' "$1" | LC_ALL=C awk '
                !seen && /^Error: / {
                    seen = 1
                    if (match($0, /evpn\.nodes: (duplicate (node name at|vtepIP at|peerAddress in uplinks of node) index [0-9]+|duplicate interface in uplink index [0-9]+ of node index [0-9]+|activeBackup requires (at least two uplinks|exactly one active uplink|at least one backup uplink) on node index [0-9]+|node index [0-9]+ uplink index [0-9]+ (must set role to active or backup when activeBackup is enabled|role must be active or backup)|uplink index [0-9]+ of node index [0-9]+ is missing interface|node index [0-9]+ unnumbered uplink index [0-9]+ must omit (peerAddress|address)|node index [0-9]+ numbered uplink index [0-9]+ requires peerAddress)/) ||
                        match($0, /evpn\.nodes: node index [0-9]+ (needs exactly one secondaryUplinks entry|secondaryUplinks entry requires (interface|address|peerAddress|peerASN)|has its secondaryUplinks interface in uplinks|has secondaryUplinks but evpn\.secondaryVtepCIDR is empty|asn must equal evpn\.bgp\.asn when evpn\.secondaryVtepCIDR is set)/) ||
                        match($0, /evpn\.secondaryVtepCIDR: (needs evpn\.enabled|must differ from evpn\.vtepCIDR)/))
                        print substr($0, RSTART, RLENGTH)
                    next
                }' >&2 ;;
        *)
            # Any other failure keeps the generic line above. Only the
            # diagnostics Helm itself writes are echoed back: the
            # chart-relative template location, or the first values
            # schema field path. Both are read from the first "Error: "
            # line, because a fail/required message or a rejected value
            # can hold a newline followed by text shaped like a second
            # error or schema item. Helm prints chart warnings before the
            # error, so the scan starts at the first error line rather
            # than the first line of output. Nothing is read past the
            # first schema item: later items cannot be told apart from
            # such echoed text. A failure without a recognizable marker
            # keeps the generic line alone. An open schema map in
            # _LIB_OPEN_SCHEMA_MAPS carries caller-supplied entry keys (a
            # serviceMonitor label that is a hostname, for example), and
            # such a key can appear in the path, so the path is printed
            # as the map root without the entry key.
            # A path that matches a rule in _LIB_SCHEMA_CONSTRAINTS also
            # gets that rule's value-free constraint text.
            local maps="${_LIB_OPEN_SCHEMA_MAPS[*]}" constraints=''
            printf -v constraints '%s\n' "${_LIB_SCHEMA_CONSTRAINTS[@]}"
            # The rule table spans lines, and an awk -v value is escape
            # processed and interpreted by the host's awk: pass it through
            # the environment so every awk reads it verbatim.
            printf '%s\n' "$1" | LC_ALL=C OSAC_SCHEMA_CONSTRAINTS="${constraints}" \
                awk -v q="'" -v maps="${maps}" '
                BEGIN {
                    constraints = ENVIRON["OSAC_SCHEMA_CONSTRAINTS"]
                    n_maps = split(maps, map_path, " ")
                    n_rules = split(constraints, rule, "\n")
                    for (i = 1; i <= n_rules; i++) {
                        sep = index(rule[i], "|")
                        if (sep > 0) {
                            r_path[i] = substr(rule[i], 1, sep - 1)
                            r_text[i] = substr(rule[i], sep + 1)
                        }
                    }
                }
                # Constraint text for a rejected path, or "" when the path
                # is not one of the rules listed above.
                function constraint(path,    dot, i) {
                    dot = path
                    gsub(/\//, ".", dot)
                    # Reader names are validated per entry, so the path
                    # from Helm carries the index; match it without one.
                    if (dot ~ /^metering\.readers\.[0-9]+\.name$/)
                        dot = "metering.readers.name"
                    for (i = 1; i <= n_rules; i++)
                        if (dot == r_path[i])
                            return r_text[i]
                    return ""
                }
                # The field path plus, when known, the violated constraint.
                function schema_error(path,    text) {
                    text = constraint(path)
                    if (text != "")
                        print path ": violates the values schema: " text
                    else
                        print path ": violates the values schema"
                }
                # Dotted name of the open values-schema map the path
                # enters, or "" when it enters none. The segment after the
                # map name is a caller-supplied key; Helm 4 separates
                # path segments with a slash and Helm 3 with a dot.
                function open_map(path,    slash, i) {
                    slash = path
                    gsub(/\//, ".", slash)
                    for (i = 1; i <= n_maps; i++)
                        if (index(slash, map_path[i] ".") == 1)
                            return map_path[i]
                    return ""
                }
                !seen && /^Error: / {
                    seen = 1
                    if ($0 ~ /^Error: execution error at \(/) {
                        loc = $0
                        sub(/^Error: execution error at \(/, "", loc)
                        sub(/\):.*/, "", loc)
                        if (loc ~ /^[A-Za-z0-9_.\/-]+:[0-9]+:[0-9]+$/)
                            print "template check failed in " loc \
                                " (message suppressed)"
                    } else if ($0 ~ /^Error: failed parsing --set-file data:/) {
                        # Helm names the file it could not read; the path
                        # can carry customer data, so only the argument is
                        # reported.
                        print "--set-file input could not be read; check" \
                            " OIDC_IDP_CA_FILE and other --set-file" \
                            " arguments"
                    } else if ($0 ~ /^Error: open / \
                        || $0 ~ /^Error: failed to parse /) {
                        # Helm names the file it could not read or parse
                        # and may add a reason that can quote a caller
                        # value, so only the input class is reported.
                        print "a values file (-f/--values) could not be" \
                            " read or parsed; check INFRA_VALUES_EXTRA," \
                            " INSTANCE_VALUES_EXTRA and EXTRA_HELM_ARGS"
                    } else if ($0 ~ /^Error: unknown (shorthand )?flag/) {
                        # Helm echoes the rejected flag, which is caller
                        # input, so only the input class is reported.
                        print "an unknown Helm flag was passed; check" \
                            " EXTRA_HELM_ARGS and other *_HELM_ARGS inputs"
                    } else if ($0 ~ /^Error: values don/) {
                        schema = 1
                    }
                    next
                }
                schema && !done {
                    done = 1
                    if (match($0, "^- at " q "[^" q "]*" q ":")) {
                        path = substr($0, RSTART + 6, RLENGTH - 8)
                        # Helm 4 writes the path with a leading slash; drop
                        # it so both schema error formats name the field the
                        # same way.
                        sub(/^\//, "", path)
                        map = open_map(path)
                        if (map != "")
                            print map ": violates the values schema"
                        else if (path ~ /^[A-Za-z0-9_.~\/-]+$/)
                            schema_error(path)
                    } else if (match($0, "^- [A-Za-z0-9_.()-]+: ")) {
                        path = substr($0, RSTART + 2, RLENGTH - 4)
                        map = open_map(path)
                        if (map != "")
                            print map ": violates the values schema"
                        else
                            schema_error(path)
                    } else if ($0 !~ /^- /) {
                        # Only the chart-name line precedes the first item;
                        # any other non-item line means the schema block
                        # ended. A `- ` line that no branch recognizes is
                        # still an item (a Helm 3 path can hold characters
                        # outside the pattern), so scanning stays stopped:
                        # a line after it could be echoed rejected input.
                        done = 0
                    }
                }' >&2 ;;
    esac
}

# Extract the NetBox token Secret identity the osac chart renders for the
# bridged placeholder token: the Secret whose stringData carries the
# placeholder is the one the bmf subchart creates from
# bmf.secrets.netboxToken / bmf.netbox.tokenSecretKey. Prints the name,
# namespace, and key, one per line.
# Usage: netbox_render_secret_identity RENDER PLACEHOLDER_TOKEN
netbox_render_secret_identity() {
    local render="$1" placeholder="$2"
    printf '%s\n' "${render}" | awk -v ph="${placeholder}" '
        /^---$/ { kind = ""; name = ""; ns = ""; next }
        /^kind: / { kind = $2 }
        /^  name: / { if (name == "") name = $2 }
        /^  namespace: / { if (ns == "") ns = $2 }
        index($0, ph) != 0 && kind == "Secret" && !done {
            key = $1
            sub(/:$/, "", key)
            gsub(/"/, "", key)
            gsub(/"/, "", name)
            gsub(/"/, "", ns)
            print name
            print ns
            print key
            done = 1
        }'
}

# Verify read-only, against the cluster, that the NetBox token Secret the
# osac chart reads already exists with the right key: with no seed hook,
# the token can only come from a Secret created outside this install
# (which `helm upgrade` reads through lookup even though `helm template`
# cannot). The lookup prints no Secret content -- only whether the key
# exists -- so the gate accepts exactly the installs that would succeed
# and still rejects a missing Secret or key before any cluster change.
# The identity fields are restricted to a safe charset because they are
# interpolated into the kubectl go-template; anything else cannot be
# verified safely, so it fails closed with the underlying token error.
# Tries kubectl, then oc; with neither available, or no reachable
# cluster, the lookup fails closed the same way.
# Usage: netbox_existing_secret_matches RENDER PLACEHOLDER_TOKEN
netbox_existing_secret_matches() {
    local render="$1" placeholder="$2"
    local identity name ns key cli out
    identity=$(netbox_render_secret_identity "${render}" "${placeholder}")
    name=$(printf '%s\n' "${identity}" | sed -n 1p)
    ns=$(printf '%s\n' "${identity}" | sed -n 2p)
    key=$(printf '%s\n' "${identity}" | sed -n 3p)
    [ -n "${name}" ] && [ -n "${ns}" ] && [ -n "${key}" ] || return 1
    case "${name}${ns}${key}" in
        *[!A-Za-z0-9._-]*) return 1 ;;
    esac
    for cli in kubectl oc; do
        command -v "${cli}" >/dev/null 2>&1 || continue
        # The gate runs before any cluster change, so a kubeconfig that
        # names an unreachable cluster must not hold it open indefinitely.
        if out=$("${cli}" get secret "${name}" -n "${ns}" --request-timeout=15s \
            -o go-template="{{if index .data \"${key}\"}}present{{end}}" \
            2>/dev/null); then
            [ "${out}" = "present" ]
            return
        fi
    done
    return 1
}

# Print the NetBox token Secret identity fields where the osac chart's
# render diverges from the seed hook's (empty when they match), and return
# 1 when the chart's identity cannot be determined. Callers decide whether
# a difference is fatal: a pre-existing Secret under the chart's identity
# still makes the install work, so render_osac_chart_offline tries that
# before reporting a mismatch.
# Usage: netbox_seed_identity_differing RENDER PLACEHOLDER_TOKEN
netbox_seed_identity_differing() {
    local render="$1" placeholder="$2"
    local identity bmf_name bmf_ns bmf_key differing=""
    identity=$(netbox_render_secret_identity "${render}" "${placeholder}")
    bmf_name=$(printf '%s\n' "${identity}" | sed -n 1p)
    bmf_ns=$(printf '%s\n' "${identity}" | sed -n 2p)
    bmf_key=$(printf '%s\n' "${identity}" | sed -n 3p)
    [ -n "${bmf_name}" ] && [ -n "${bmf_key}" ] || return 1
    [ "${bmf_name}" != "${NETBOX_SEED_SECRET_NAME}" ] && differing="name"
    [ "${bmf_ns}" != "${NETBOX_SEED_SECRET_NS}" ] \
        && differing="${differing:+${differing}, }namespace"
    [ "${bmf_key}" != "${NETBOX_SEED_SECRET_KEY}" ] \
        && differing="${differing:+${differing}, }key"
    printf '%s\n' "${differing}"
}

# Compare the NetBox token Secret identity the osac chart renders with the
# seed hook's identity exported by netbox_seed_check, after
# render_osac_chart_offline has ruled out a pre-existing Secret. Any
# remaining mismatch fails the gate before a cluster change; the message
# names which identity fields differ, never their values -- Secret names
# and keys are customer-supplied and can carry internal identifiers, and
# the gate's errors reach the terminal and CI logs.
# Usage: netbox_seed_identity_matches RENDER PLACEHOLDER_TOKEN
netbox_seed_identity_matches() {
    local render="$1" placeholder="$2"
    local differing
    if ! differing=$(netbox_seed_identity_differing "${render}" \
        "${placeholder}"); then
        echo "ERROR: could not determine which NetBox token Secret the osac chart reads; no cluster changes were made." >&2
        return 1
    fi
    if [ -n "${differing}" ]; then
        echo "ERROR: NetBox token Secret identity mismatch (differing: ${differing}): the osac chart's NetBox token Secret settings (bmf.secrets.netboxToken, bmf.netbox.tokenSecretKey, and the release namespace) do not match the infra seed hook's (netbox.apiTokenSecret, osacNamespace); no cluster changes were made. Align the osac chart settings with the seed hook and retry, or pre-create the chart's Secret with the required key. The differing values are deliberately not printed: they are customer-supplied Secret names and keys that can carry internal identifiers." >&2
        return 1
    fi
    return 0
}

# Export NETBOX_TOKEN_SEEDED=1 plus the seed hook's Secret identity --
# NETBOX_SEED_SECRET_NAME, NETBOX_SEED_SECRET_NS, and NETBOX_SEED_SECRET_KEY
# -- when the given infra-chart render deploys the netbox-token-seed hook:
# the post-install Job that creates the NetBox token Secret during
# install-infra, before install-osac renders. render_osac_chart_offline may
# bridge a missing NetBox token only when this is set and the identity
# matches the Secret the osac chart reads. Never fails: the gate renders
# the infra chart itself with full error reporting right before this runs,
# so here a render failure simply counts as not seeded. Must run in the
# same shell as render_osac_chart_offline -- make recipe lines are separate
# shells, so the gate calls both in one recipe line.
#
# The release-prefixed names ("-netbox-token-seed", from
# {{ .Release.Name }}-netbox-token-seed) are the discriminator: the hook's
# script ConfigMap key "netbox-token-seed.sh" renders unconditionally, while
# the Job, ServiceAccount, and RBAC carrying the prefixed name are gated on
# netbox.enabled.
#
# The identity is read from the rendered hook itself -- the Job's OPERATOR_NS
# and SECRET_NAME env values and the Secret key in the seed script's
# `oc create secret --from-literal=<key>=` call -- so it follows the values
# this install actually renders instead of assuming defaults. The key is
# extracted only from the netbox-token-seed.sh block of the hook-scripts
# ConfigMap: other hook scripts create Secrets of their own. If any part of
# the identity cannot be extracted the hook counts as not seeded, leaving
# the bridge off so the gate reports the underlying token error rather than
# bridging an unverifiable identity.
#
# The bridge is accepted only when the same make invocation installs the
# infra chart: NETBOX_SEED_WILL_RUN=1, exported by the Makefile's gate
# recipes for install, install-infra, and install-multicluster. A
# standalone `make install-osac` never runs the seed hook, so there the
# hook counts as not seeded and render_osac_chart_offline falls back to the
# read-only Secret lookup; otherwise the gate would pass an install that
# fails only after the namespace and license Secret are written.
#
# Usage: netbox_seed_check RELEASE CHART [HELM_ARGS...]
netbox_seed_check() {
    local render
    NETBOX_TOKEN_SEEDED=0
    NETBOX_SEED_SECRET_NAME=""
    NETBOX_SEED_SECRET_NS=""
    NETBOX_SEED_SECRET_KEY=""
    if [ "${NETBOX_SEED_WILL_RUN:-0}" != "1" ]; then
        export NETBOX_TOKEN_SEEDED NETBOX_SEED_SECRET_NAME \
            NETBOX_SEED_SECRET_NS NETBOX_SEED_SECRET_KEY
        return 0
    fi
    if render=$(helm template "$@" 2>/dev/null); then
        case "${render}" in
            *-netbox-token-seed*)
                # Scoped to the seed Job's own document: other rendered
                # resources (e.g. the NetBox Deployment's extraEnvs) can
                # carry env entries named SECRET_NAME or OPERATOR_NS, and
                # search state must not leak across document boundaries.
                NETBOX_SEED_SECRET_NS=$(printf '%s\n' "${render}" \
                    | awk '/^---$/ { in_seed = 0; want = 0; kind = ""; next }
                           /^kind: / { kind = $2 }
                           /^  name: / && kind == "Job" \
                               && /-netbox-token-seed$/ { in_seed = 1; next }
                           in_seed && /^ *- name: OPERATOR_NS$/ { want = 1; next }
                           in_seed && want && /^ *value: / && !done {
                               gsub(/"/, "", $2); print $2; done = 1 }')
                NETBOX_SEED_SECRET_NAME=$(printf '%s\n' "${render}" \
                    | awk '/^---$/ { in_seed = 0; want = 0; kind = ""; next }
                           /^kind: / { kind = $2 }
                           /^  name: / && kind == "Job" \
                               && /-netbox-token-seed$/ { in_seed = 1; next }
                           in_seed && /^ *- name: SECRET_NAME$/ { want = 1; next }
                           in_seed && want && /^ *value: / && !done {
                               gsub(/"/, "", $2); print $2; done = 1 }')
                NETBOX_SEED_SECRET_KEY=$(printf '%s\n' "${render}" \
                    | awk '/^  netbox-token-seed\.sh:/ { in_script = 1; next }
                           in_script && /^  [^ ]/ { in_script = 0 }
                           in_script && /--from-literal=/ && !done {
                               line = $0
                               sub(/^.*--from-literal=/, "", line)
                               sub(/=.*/, "", line)
                               print line
                               done = 1
                           }')
                if [ -n "${NETBOX_SEED_SECRET_NAME}" ] \
                    && [ -n "${NETBOX_SEED_SECRET_NS}" ] \
                    && [ -n "${NETBOX_SEED_SECRET_KEY}" ]; then
                    NETBOX_TOKEN_SEEDED=1
                fi
                ;;
        esac
    fi
    export NETBOX_TOKEN_SEEDED NETBOX_SEED_SECRET_NAME \
        NETBOX_SEED_SECRET_NS NETBOX_SEED_SECRET_KEY
}

# Retry a condition until it succeeds or times out, optionally running a command each iteration
# Usage: retry_until <timeout_seconds> <interval_seconds> <condition_command> [loop_command]
# Returns: 0 on success, 1 on timeout
retry_until() {
    local timeout="$1"
    local interval="$2"
    local condition="$3"
    local loop_cmd="${4:-}"

    local start=${SECONDS}
    until eval "${condition}"; do
        if (( SECONDS - start >= timeout )); then
            return 1
        fi
        [[ -n "${loop_cmd}" ]] && eval "${loop_cmd}" || true
        sleep "${interval}"
    done
}

# Wait for a namespace to finish terminating if it exists in Terminating state
# Usage: wait_for_namespace_cleanup <namespace> [timeout_seconds]
wait_for_namespace_cleanup() {
    local namespace="$1"
    local timeout="${2:-300}"

    if oc get namespace "${namespace}" &>/dev/null && \
       [[ "$(oc get namespace "${namespace}" -o jsonpath='{.status.phase}')" == "Terminating" ]]; then
        echo "Waiting for namespace ${namespace} to finish terminating..."
        local wait_output wait_status
        if wait_output=$(oc wait --for=delete "namespace/${namespace}" --timeout="${timeout}s" 2>&1); then
            return 0
        else
            wait_status=$?
        fi

        # Finalizers can run resource cleanup, so do not remove them for API or auth errors.
        if [[ "${wait_output}" != *"timed out waiting for the condition"* ]]; then
            echo "ERROR: failed while waiting for namespace ${namespace}: ${wait_output}" >&2
            return "${wait_status}"
        fi

        echo "WARNING: namespace ${namespace} stuck in Terminating state, removing finalizers..."
        oc get namespace "${namespace}" -o json \
            | python3 -c "import json,sys; ns=json.load(sys.stdin); ns['spec']['finalizers']=[]; json.dump(ns,sys.stdout)" \
            | oc replace --raw "/api/v1/namespaces/${namespace}/finalize" -f - >/dev/null 2>&1 || true
        oc wait --for=delete "namespace/${namespace}" --timeout=60s 2>/dev/null || {
            echo "ERROR: namespace ${namespace} still exists after finalizer removal."
            exit 1
        }
    fi
}

# Wait for a namespace to exist and a resource within it to match a condition
# Usage: wait_for_resource <resource> <condition> [timeout_seconds] [namespace]
wait_for_resource() {
    local resource="$1"
    local condition="$2"
    local timeout="${3:-300}"
    local namespace="${4:-}"
    local ns_args=()

    if [[ -n "${namespace}" ]]; then
        ns_args=(-n "${namespace}")

        retry_until 300 5 '[[ -n "$(oc get namespace --ignore-not-found "${namespace}")" ]]' || {
            echo "Timed out waiting for namespace ${namespace} to exist"
            exit 1
        }
    fi

    retry_until 300 5 '[[ -n "$(oc get "${resource}" --ignore-not-found ${ns_args[@]+"${ns_args[@]}"})" ]]' || {
        echo "Timed out waiting for ${resource} to exist"
        exit 1
    }

    oc wait --for="${condition}" "${resource}" ${ns_args[@]+"${ns_args[@]}"} --timeout="${timeout}s"
}

# Wait for what the osac-infra release leaves starting when its
# `helm upgrade --install --wait-for-jobs` returns. That flag waits for hook
# Jobs, not for Deployments, so the bundled PostgreSQL pod (it needs its server
# certificate first) and the default CA issuer can still be coming up when the
# next step starts. Each resource is waited for only if the profile created it.
# Usage: wait_for_infra_ready <cli> [timeout_seconds]
wait_for_infra_ready() {
    local cli="$1"
    local timeout="${2:-300}"
    local entry resource namespace condition found rc message lookup_err
    local -a ns_args
    local -a targets=(
        "clusterissuer/default-ca||condition=Ready"
        "deployment/postgres|osac-infra|condition=Available"
        "kafka/osac-kafka|osac-kafka|condition=Ready"
    )

    for entry in "${targets[@]}"; do
        IFS='|' read -r resource namespace condition <<<"${entry}"
        ns_args=()
        [[ -n "${namespace}" ]] && ns_args=(-n "${namespace}")

        # A resource the profile did not create is skipped: the object is absent
        # (empty output) or its CRD is not installed. Any other failure (API
        # unreachable, forbidden, timed out) is an error and not "absent".
        lookup_err="$(mktemp)"
        rc=0
        found="$("${cli}" get "${resource}" "${ns_args[@]+"${ns_args[@]}"}" --ignore-not-found -o name --request-timeout=15s 2>"${lookup_err}")" || rc=$?
        message="$(<"${lookup_err}")"
        rm -f "${lookup_err}"
        if (( rc != 0 )); then
            if [[ "${message}" == *"the server doesn't have a resource type"* ]]; then
                continue
            fi
            echo "ERROR: could not look up ${resource}: ${message}" >&2
            return 1
        fi
        [[ -n "${found}" ]] || continue
        echo "Waiting for ${resource} (${condition}, up to ${timeout}s)..."
        "${cli}" wait --for="${condition}" "${resource}" "${ns_args[@]+"${ns_args[@]}"}" --timeout="${timeout}s" || {
            echo "ERROR: ${resource} did not reach ${condition} within ${timeout}s" >&2
            return 1
        }
    done
}

# Retry a command until it succeeds or times out.
# All output (stdout/stderr) is preserved on every attempt.
# Usage: retry_command <timeout_seconds> <interval_seconds> <command> [args...]
retry_command() {
    local timeout="$1"
    local interval="$2"
    shift 2
    local start=${SECONDS}
    local attempt=1
    while true; do
        local elapsed=$(( SECONDS - start ))
        echo "  retry_command[attempt=${attempt} elapsed=${elapsed}s timeout=${timeout}s]: $*"
        local rc=0
        "$@" || rc=$?
        if (( rc == 0 )); then
            echo "  retry_command: succeeded on attempt ${attempt} after $(( SECONDS - start ))s"
            return 0
        fi
        if (( SECONDS - start >= timeout )); then
            echo "  retry_command: FAILED after ${attempt} attempts, $(( SECONDS - start ))s elapsed (exit code ${rc})"
            return "${rc}"
        fi
        echo "  retry_command: exit code ${rc}, retrying in ${interval}s..."
        sleep "${interval}"
        attempt=$(( attempt + 1 ))
    done
}

# HTTP request with retry. Outputs response body on success.
# Returns 1 and prints ERROR to stderr on persistent failure.
# Usage: http_retry <error_msg> <retries> <interval> [curl_args...]
http_retry() {
    local err_msg="$1" retries="$2" interval="$3"
    shift 3
    for attempt in $(seq 1 "$retries"); do
        curl -sS --fail-with-body "$@" && return 0
        if (( attempt < retries )); then
            echo "  http_retry: attempt ${attempt}/${retries} failed, retrying in ${interval}s..." >&2
            sleep "$interval"
        fi
    done
    echo "ERROR: ${err_msg}" >&2
    return 1
}

# HTTP request with retry + jq parsing. Outputs parsed value on success.
# Returns 1 and prints ERROR to stderr on persistent failure.
# Usage: http_json <error_msg> <retries> <interval> <jq_filter> [curl_args...]
http_json() {
    local err_msg="$1" retries="$2" interval="$3" filter="$4"
    shift 4
    local result
    for attempt in $(seq 1 "$retries"); do
        if result=$(curl -sS --fail-with-body "$@" | jq -r "$filter"); then
            printf '%s\n' "$result"
            return 0
        fi
        if (( attempt < retries )); then
            echo "  http_json: attempt ${attempt}/${retries} failed, retrying in ${interval}s..." >&2
            sleep "$interval"
        fi
    done
    echo "ERROR: ${err_msg}" >&2
    return 1
}

# Usage: get_fulfillment_access_token <issuer_url> <client_id> <client_secret> [curl_args...]
get_fulfillment_access_token() {
    if (($# < 3)); then
        echo "ERROR: Fulfillment client credentials are not configured." >&2
        return 1
    fi

    local issuer_url="$1" client_id="$2" client_secret="$3"
    shift 3
    local -a curl_args=("$@")

    if [[ -z "${issuer_url}" || -z "${client_id}" || -z "${client_secret}" ]]; then
        echo "ERROR: Fulfillment client credentials are not configured." >&2
        return 1
    fi
    if [[ "${issuer_url}" != https://* ]]; then
        echo "ERROR: Fulfillment token issuer URL must use HTTPS." >&2
        return 1
    fi

    local secret_file
    if ! secret_file=$(mktemp); then
        echo "ERROR: unable to prepare the Fulfillment token request." >&2
        return 1
    fi
    if ! chmod 600 "${secret_file}" || ! printf '%s' "${client_secret}" > "${secret_file}"; then
        rm -f "${secret_file}"
        echo "ERROR: unable to prepare the Fulfillment token request." >&2
        return 1
    fi

    local token_url="${issuer_url%/}/protocol/openid-connect/token"
    local response
    if ! response=$(curl --silent --show-error --fail \
        --connect-timeout 5 --max-time 30 \
        "${curl_args[@]}" \
        --request POST \
        --data-urlencode 'grant_type=client_credentials' \
        --data-urlencode "client_id=${client_id}" \
        --data-urlencode "client_secret@${secret_file}" \
        "${token_url}"); then
        rm -f "${secret_file}"
        echo "ERROR: Fulfillment token request failed." >&2
        return 1
    fi
    rm -f "${secret_file}"

    local access_token
    if ! access_token=$(printf '%s' "${response}" | python3 -c '
import json
import sys

try:
    token = json.load(sys.stdin).get("access_token")
except (json.JSONDecodeError, AttributeError):
    sys.exit(1)

if not isinstance(token, str) or not token:
    sys.exit(1)

sys.stdout.write(token)
'); then
        echo "ERROR: Fulfillment token response was invalid." >&2
        return 1
    fi

    printf '%s\n' "${access_token}"
}

# Usage: get_fulfillment_service_account_token <namespace> [curl-args...]
# Resolve the public issuer URL and service-account credentials from the
# installer's existing ConfigMap and Secret, then exchange them for a token.
get_fulfillment_service_account_token() {
    if (($# < 1)) || [[ -z "$1" ]]; then
        echo "ERROR: Fulfillment client credentials are not configured." >&2
        return 1
    fi

    local namespace="$1"
    shift
    local auth_config issuer_url client_id_secret_name client_id_secret_key
    local client_secret_secret_name client_secret_secret_key
    local encoded_client_id encoded_client_secret client_id client_secret
    local auth_config_map_output auth_config_map auth_config_map_name auth_config_map_count

    if ! auth_config_map_output=$(kubectl -n "${namespace}" get configmap \
        -l 'osac.openshift.io/fulfillment-auth-config=true' \
        -o name \
        2>/dev/null); then
        echo "ERROR: Fulfillment issuer configuration is unavailable." >&2
        return 1
    fi
    auth_config_map_name=""
    auth_config_map_count=0
    if [[ -n "${auth_config_map_output}" ]]; then
        while IFS= read -r auth_config_map; do
            [[ -n "${auth_config_map}" ]] || continue
            auth_config_map_name="${auth_config_map}"
            auth_config_map_count=$((auth_config_map_count + 1))
        done <<< "${auth_config_map_output}"
    fi
    if ((auth_config_map_count != 1)); then
        echo "ERROR: expected exactly one Fulfillment auth ConfigMap, found ${auth_config_map_count}." >&2
        return 1
    fi
    if ! auth_config=$(kubectl -n "${namespace}" get "${auth_config_map_name}" \
        -o 'jsonpath={.data.OSAC_FULFILLMENT_ISSUER_URL}{"\t"}{.data.OSAC_FULFILLMENT_CLIENT_ID_SECRET_NAME}{"\t"}{.data.OSAC_FULFILLMENT_CLIENT_ID_SECRET_KEY}{"\t"}{.data.OSAC_FULFILLMENT_CLIENT_SECRET_SECRET_NAME}{"\t"}{.data.OSAC_FULFILLMENT_CLIENT_SECRET_SECRET_KEY}' \
        2>/dev/null); then
        echo "ERROR: Fulfillment issuer configuration is unavailable." >&2
        return 1
    fi
    IFS=$'\t' read -r issuer_url client_id_secret_name client_id_secret_key \
        client_secret_secret_name client_secret_secret_key <<< "${auth_config}"
    if [[ -z "${issuer_url}" || -z "${client_id_secret_name}" || -z "${client_id_secret_key}" \
        || -z "${client_secret_secret_name}" || -z "${client_secret_secret_key}" ]]; then
        echo "ERROR: Fulfillment client credentials are unavailable." >&2
        return 1
    fi
    if ! encoded_client_id=$(kubectl -n "${namespace}" get secret "${client_id_secret_name}" \
        -o "jsonpath={.data['${client_id_secret_key}']}" 2>/dev/null); then
        echo "ERROR: Fulfillment client credentials are unavailable." >&2
        return 1
    fi
    if ! encoded_client_secret=$(kubectl -n "${namespace}" get secret "${client_secret_secret_name}" \
        -o "jsonpath={.data['${client_secret_secret_key}']}" 2>/dev/null); then
        echo "ERROR: Fulfillment client credentials are unavailable." >&2
        return 1
    fi

    if ! client_id=$(printf '%s' "${encoded_client_id}" | python3 -c '
import base64
import sys

try:
    value = base64.b64decode(sys.stdin.buffer.read(), validate=True)
    sys.stdout.buffer.write(value)
except (ValueError, base64.binascii.Error):
    sys.exit(1)
'); then
        echo "ERROR: Fulfillment client credentials are invalid." >&2
        return 1
    fi
    unset encoded_client_id
    if ! client_secret=$(printf '%s' "${encoded_client_secret}" | python3 -c '
import base64
import sys

try:
    value = base64.b64decode(sys.stdin.buffer.read(), validate=True)
    sys.stdout.buffer.write(value)
except (ValueError, base64.binascii.Error):
    sys.exit(1)
'); then
        echo "ERROR: Fulfillment client credentials are invalid." >&2
        return 1
    fi
    unset encoded_client_secret

    get_fulfillment_access_token "${issuer_url}" "${client_id}" "${client_secret}" "$@"
}

# Release-line versioning. Every artifact built from a branch shares the
# X.Y recorded in that branch's RELEASE_LINE file; each component and the
# umbrella keep their own Z and their own rc.N inside that line. A release
# version is X.Y.Z or X.Y.Z-rc.N, nothing else. Each number has at most six
# digits, which keeps the sort key below and patch arithmetic in range.
#
# Lookups are name-based (git tag -l), not ancestry-based: release tags sit
# on throwaway temp-branch commits that are never merged back, so an
# ancestry walk can never see them. Tags are not branch-scoped either,
# which is why every lookup filters by line.
readonly RELEASE_VERSION_RE='^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})(-rc\.([1-9][0-9]{0,5}))?$'

# Usage: read_release_line <repo_root>
read_release_line() {
    local file="$1/RELEASE_LINE"
    local line

    if [[ ! -r "${file}" ]]; then
        echo "ERROR: ${file} not found — every branch must record its release line (X.Y)" >&2
        return 1
    fi
    line=$(tr -d '[:space:]' < "${file}")
    if [[ ! "${line}" =~ ^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$ ]]; then
        echo "ERROR: ${file} must contain a release line of the form X.Y" >&2
        return 1
    fi
    echo "${line}"
}

# Usage: is_release_version <version>
is_release_version() {
    [[ "$1" =~ ${RELEASE_VERSION_RE} ]]
}

# Usage: is_prerelease_version <version>
is_prerelease_version() {
    [[ "$1" == *-* ]]
}

# Usage: release_line_of <version>
release_line_of() {
    local base="${1%%-*}"
    echo "${base%.*}"
}

# Fixed-width key that sorts in semver precedence: a stable version ranks
# above every rc of the same X.Y.Z, and rc numbers compare numerically.
_release_version_key() {
    [[ "$1" =~ ${RELEASE_VERSION_RE} ]] || return 1
    local rc="${BASH_REMATCH[5]:-}"
    printf '%010d%010d%010d%d%010d\n' \
        "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}" \
        "$([[ -z "${rc}" ]] && echo 1 || echo 0)" "${rc:-0}"
}

# Usage: release_version_gt <a> <b>
release_version_gt() {
    local a b
    a=$(_release_version_key "$1") || return 1
    b=$(_release_version_key "$2") || return 1
    [[ "${a}" > "${b}" ]]
}

# Print the highest <prefix>/v<version> in the given release line, without
# the prefix. Prints nothing and returns 1 when the line has no version.
# Nightly tags never match the release grammar, so they are ignored.
# Usage: resolve_line_version <repo_path> <tag_prefix> <line> [stable-only]
resolve_line_version() {
    local path="$1" prefix="$2" line="$3" stable_only="${4:-}"
    local tag version key best="" best_key=""

    if [[ ! "${prefix}" =~ ^[a-zA-Z0-9_-]+$ ]]; then
        echo "ERROR: invalid tag prefix '${prefix}' — must match [a-zA-Z0-9_-]+" >&2
        return 1
    fi

    while IFS= read -r tag; do
        version="${tag#"${prefix}"/v}"
        is_release_version "${version}" || continue
        [[ "$(release_line_of "${version}")" == "${line}" ]] || continue
        if [[ -n "${stable_only}" ]] && is_prerelease_version "${version}"; then
            continue
        fi
        key=$(_release_version_key "${version}")
        if [[ -z "${best_key}" || "${key}" > "${best_key}" ]]; then
            best="${version}"
            best_key="${key}"
        fi
    done < <(git -C "${path}" tag -l "${prefix}/v${line}.*")

    [[ -n "${best}" ]] || return 1
    echo "${best}"
}

# Base for a nightly version: the patch after the line's latest stable
# release, or X.Y.0 while the line has none, so a nightly never sorts below
# a stable release it was built after.
# Usage: nightly_base_version <repo_path> <tag_prefix> <line>
nightly_base_version() {
    local path="$1" prefix="$2" line="$3"
    local latest

    if latest=$(resolve_line_version "${path}" "${prefix}" "${line}" stable-only); then
        echo "${line}.$(( ${latest##*.} + 1 ))"
    else
        echo "${line}.0"
    fi
}

# True if <prefix>/v<version> already exists as a tag reachable from this
# checkout. Used by release mode to decide whether an explicitly-requested
# component_versions entry needs a real build (doesn't exist yet) or can
# just be pinned like any other already-released version (OSAC-5337).
# Usage: real_tag_exists <prefix> <version>
real_tag_exists() {
    local prefix="$1" version="$2"
    git rev-parse -q --verify "refs/tags/${prefix}/v${version}^{commit}" >/dev/null 2>&1
}

# Resolve the nearest real (non-nightly) bare vX.Y.Z release tag reachable from an
# external repo path (e.g. osac-ui, which tags v0.0.5 rather than osac-ui/v0.0.5).
# Pre-release-only tags (e.g. v0.0.1-rc1) are ignored; repos with no stable tag fail loud.
# Usage: resolve_bare_release_tag <repo_path>
resolve_bare_release_tag() {
    local path="$1"
    local tag
    local validate_regex='^v[0-9]+\.[0-9]+\.[0-9]+$'

    while IFS= read -r tag; do
        [[ -z "${tag}" ]] && continue
        [[ "${tag}" == *-nightly* ]] && continue
        if [[ "${tag}" =~ ${validate_regex} ]]; then
            echo "${tag}"
            return 0
        fi
    done < <(git -C "${path}" tag -l 'v[0-9]*.[0-9]*.[0-9]*' --merged HEAD --sort=-v:refname 2>/dev/null)

    echo "ERROR: no real (non-nightly) vX.Y.Z release tag reachable from ${path} — refusing to guess a version" >&2
    return 1
}

readonly POSTGRES_INSTALL_DOC="../fulfillment-service/docs/INSTALL.md"

# PostgreSQL prerequisite helpers (production install via setup.sh).

_postgres_prereq_error() {
    echo "ERROR: $1" >&2
    echo "Deploy in-cluster PostgreSQL via an operator per ${POSTGRES_INSTALL_DOC}" >&2
    exit 1
}

_bundled_postgres_enabled() {
    local values_file="$1"
    [[ -r "${values_file}" ]] || return 2
    awk '
        /^bundledPostgres:/ { bp=1; next }
        bp && /^[^[:space:]#]/ { bp=0 }
        bp && /^[[:space:]]+enabled:[[:space:]]*true([[:space:]]*#.*)?$/ { found=1 }
        END { exit !found }
    ' "$values_file"
}

_parse_db_host_from_url() {
    local url="$1"
    case "${url}" in
        postgres://*) ;;
        postgresql://*) url="postgres://${url#postgresql://}" ;;
        *) return 1 ;;
    esac
    local hostport="${url#postgres://}"
    hostport="${hostport#*@}"
    hostport="${hostport%%/*}"
    hostport="${hostport%%\?*}"
    echo "${hostport%%:*}"
}

# Resolve a PostgreSQL host from osac-db-config URL to service and namespace.
# Prints "service target_namespace" on stdout; returns 1 if unrecognized.
_resolve_postgres_service() {
    local host="$1"
    local install_namespace="$2"
    local -a parts
    local i

    if [[ -z "${host}" ]]; then
        return 1
    fi

    if [[ "${host}" != *.* ]]; then
        printf '%s %s\n' "${host}" "${install_namespace}"
        return 0
    fi

    IFS='.' read -ra parts <<< "${host}"
    for i in "${!parts[@]}"; do
        if [[ "${parts[$i]}" == "svc" ]] && (( i >= 2 )); then
            printf '%s %s\n' "${parts[0]}" "${parts[1]}"
            return 0
        fi
    done

    if ((${#parts[@]} == 2)); then
        printf '%s %s\n' "${parts[0]}" "${parts[1]}"
        return 0
    fi

    return 1
}

_verify_postgres_endpoints() {
    local service="$1"
    local target_namespace="$2"

    oc get endpoints "${service}" -n "${target_namespace}" \
        -o jsonpath='{.subsets[0].addresses[0].ip}' 2>/dev/null | grep -q .
}

# Verify in-cluster PostgreSQL is deployed before Helm install.
# Usage: check_postgres_prerequisites <namespace> <values_file>
check_postgres_prerequisites() {
    local namespace="$1"
    local values_file="$2"
    local service target_namespace db_url db_host resolved bundled_status

    _bundled_postgres_enabled "${values_file}"
    bundled_status=$?
    if [[ ${bundled_status} -eq 2 ]]; then
        _postgres_prereq_error "Values file ${values_file} not found or unreadable."
    elif [[ ${bundled_status} -eq 0 ]]; then
        # bundledPostgres's Deployment/Service are templated inside charts/osac
        # itself and created by the very `helm upgrade --install osac --wait`
        # this check runs ahead of -- nothing to verify yet, and checking now
        # would always fail (the Service doesn't exist until that install
        # creates it). The chart's own --wait covers Postgres readiness.
        echo "bundledPostgres enabled -- readiness will be verified by the chart's own install --wait."
        return 0
    else
        echo "Checking in-cluster PostgreSQL prerequisites..."
        oc get secret osac-db-config -n "${namespace}" &>/dev/null || \
            _postgres_prereq_error "Secret osac-db-config not found in namespace ${namespace}."
        oc get secret osac-db-client-cert -n "${namespace}" &>/dev/null || \
            _postgres_prereq_error "Secret osac-db-client-cert not found in namespace ${namespace}."

        db_url=$(oc get secret osac-db-config -n "${namespace}" \
            -o jsonpath='{.data.url}' | base64 -d 2>/dev/null || true)
        [[ -n "${db_url}" ]] || \
            _postgres_prereq_error "Secret osac-db-config in ${namespace} has an empty url key."

        db_host=$(_parse_db_host_from_url "${db_url}") || \
            _postgres_prereq_error "Secret osac-db-config in ${namespace} has an invalid PostgreSQL url."
        resolved=$(_resolve_postgres_service "${db_host}" "${namespace}") || \
            _postgres_prereq_error "Unrecognized database hostname in osac-db-config url."
        read -r service target_namespace <<< "${resolved}"
    fi

    if ! _verify_postgres_endpoints "${service}" "${target_namespace}"; then
        _postgres_prereq_error "PostgreSQL Service referenced by osac-db-config has no ready endpoints."
    fi

    echo "PostgreSQL prerequisites satisfied."
}

_LIB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${_LIB_DIR}/oc.sh"
