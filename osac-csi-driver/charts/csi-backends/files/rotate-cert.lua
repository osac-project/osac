-- The admin CLI uses an empty line to end the payload. Accept only PEM
-- blocks and keep the whole command below HAProxy's 32 KiB CLI buffer.
local max_payload = 24 * 1024
local cert_labels = { CERTIFICATE = true }
local key_labels = {
    ["PRIVATE KEY"] = true,
    ["RSA PRIVATE KEY"] = true,
    ["EC PRIVATE KEY"] = true,
}

local function read_pem(path, labels, single_block)
    local file = io.open(path, "rb")
    if not file then
        return nil
    end
    local data = file:read(max_payload + 1)
    file:close()
    if not data or #data > max_payload then
        return nil
    end

    local lines = {}
    local label
    local blocks = 0
    local has_body = false
    for line in data:gsub("\r\n", "\n"):gmatch("[^\n]+") do
        if not label then
            label = line:match("^%-%-%-%-%-BEGIN ([A-Z ]+)%-%-%-%-%-$")
            if not labels[label] or (single_block and blocks ~= 0) then
                return nil
            end
            has_body = false
        elseif line == "-----END " .. label .. "-----" and has_body then
            label = nil
            blocks = blocks + 1
        elseif line:match("^[A-Za-z0-9+/]+=*$") then
            has_body = true
        else
            return nil
        end
        lines[#lines + 1] = line
    end

    if label or blocks == 0 then
        return nil
    end
    return table.concat(lines, "\n") .. "\n"
end

local function read_pair()
    local cert = read_pem("/etc/haproxy/tls/tls.crt", cert_labels, false)
    local key = read_pem("/etc/haproxy/tls/tls.key", key_labels, true)
    if cert and key and #cert + #key <= max_payload then
        return cert .. key
    end
    return nil
end

local function cli(command)
    local socket = core.tcp()
    socket:settimeout(2)
    local response
    if socket:connect("/run/haproxy/cert.sock") and socket:send(command) == #command then
        response = socket:receive("*a")
    end
    socket:close()
    return response or ""
end

local function apply_pair(pair)
    local target = " ssl cert @/csi"
    local staged = cli("set" .. target .. " <<\n" .. pair .. "\n")
    if staged:find("Transaction created", 1, true) or staged:find("Transaction updated", 1, true) then
        if cli("commit" .. target .. "\n"):find("Success!", 1, true) then
            return true
        end
    end
    cli("abort" .. target .. "\n")
    return false
end

core.register_task(function()
    local applied
    local last_error
    while true do
        local pair = read_pair()
        local reason
        if not pair then
            reason = "serving Secret is missing or malformed"
        elseif pair ~= applied then
            -- A projection update can land between reading the cert and key.
            if pair ~= read_pair() then
                reason = "serving Secret changed during read"
            elseif apply_pair(pair) then
                applied = pair
                core.Info("VAST NFS CSI serving certificate applied")
            else
                reason = "HAProxy rejected the serving certificate update"
            end
        end
        if reason and reason ~= last_error then
            core.Warning("VAST NFS CSI: " .. reason)
        end
        last_error = reason
        core.msleep(5000)
    end
end)
