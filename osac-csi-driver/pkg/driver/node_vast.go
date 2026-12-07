package driver

import (
	"context"
	"math/rand/v2"
	"net"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"
)

const (
	vastBackend = "vast"
	nfsProtocol = "nfs"

	// Volume and publish context keys the VAST NFS driver sets for mounting.
	vipPoolFQDNContextKey      = "vip_pool_fqdn"
	vipPoolFQDNRandomPrefixKey = "vip_pool_fqdn_random_prefix"
	nfsServerIPPublishKey      = "nfs_server_ip"

	nfsPort                 = "2049"
	vipReachabilityTimeout  = 5 * time.Second
	vipRandomPrefixLength   = 4
	vipRandomPrefixAlphabet = "abcdefghijklmnopqrstuvwxyz"
)

// reachabilityChecker reports whether a host:port can be reached.
type reachabilityChecker func(ctx context.Context, hostPort string) error

// vastNFSPublishHook implements VAST NFS pre-publish VIP reachability probing
// and failed-publish placeholder tmpfs cleanup.
type vastNFSPublishHook struct {
	checkReachable reachabilityChecker
}

// defaultNodePublishHooks returns the backend/protocol publish hooks registered
// by default on NodeServer.
func defaultNodePublishHooks() map[string]nodePublishHook {
	return map[string]nodePublishHook{
		vastBackend + "/" + nfsProtocol: &vastNFSPublishHook{checkReachable: dialReachable},
	}
}

// withReachabilityChecker replaces the VAST NFS VIP reachability check.
func withReachabilityChecker(c reachabilityChecker) NodeOption {
	return func(n *NodeServer) {
		n.publishHooks[vastBackend+"/"+nfsProtocol] = &vastNFSPublishHook{checkReachable: c}
	}
}

// PrePublish dials the NFS endpoint of a VAST NFS volume on TCP 2049 before
// the vendor mounts it, failing fast with a storage-agnostic error instead of
// waiting for a long vendor mount timeout. Server logs omit hostnames and dial
// errors; guest-visible errors omit vendor and VIP pool identifiers.
//
// When publish_context["nfs_server_ip"] is present (set by ControllerPublishVolume),
// that host is probed directly. Otherwise it falls back to volume_context["vip_pool_fqdn"]
// (with a random DNS label when vip_pool_fqdn_random_prefix is non-empty).
//
// When no random prefix is generated on publish, the check is skipped if
// targetPath is already mounted (and not a leftover tmpfs placeholder) so that
// an idempotent retry of a completed publish succeeds even if the VIP is
// temporarily unreachable. When a random prefix is generated on publish, the
// vendor remounts an existing target on every publish, so a mounted target is
// probed too before the vendor can tear down a working mount.
func (h *vastNFSPublishHook) PrePublish(ctx context.Context, volumeID, targetPath string, volumeContext, publishContext map[string]string, m mounter) error {
	publishHost := stripHostBrackets(strings.TrimSpace(publishContext[nfsServerIPPublishKey]))
	fqdn := stripHostBrackets(strings.TrimSpace(volumeContext[vipPoolFQDNContextKey]))
	if publishHost == "" && fqdn == "" {
		return nil
	}

	// Without a controller-supplied nfs_server_ip, the vendor turns the random
	// prefix on for any non-empty value, including "false".
	randomPrefix := publishHost == "" && volumeContext[vipPoolFQDNRandomPrefixKey] != ""
	if !randomPrefix {
		mounted, err := m.IsMountPoint(targetPath)
		if err != nil {
			klog.Warningf("Checking whether %s is mounted: %v", targetPath, err)
		} else if mounted {
			tmpfs, tmpfsErr := m.IsTmpfsMount(targetPath)
			if tmpfsErr != nil {
				klog.Warningf("Checking whether %s is a tmpfs placeholder mount: %v", targetPath, tmpfsErr)
			} else if !tmpfs {
				klog.Infof("Target %s is already mounted, skipping the NFS reachability check", targetPath)
				return nil
			}
		}
	}

	// Prefer the controller-selected host when present; otherwise probe the
	// VIP pool FQDN shape the vendor mounts (wildcard "*.<fqdn>" when prefixed).
	host := publishHost
	if host == "" {
		host = fqdn
		if randomPrefix {
			host = randomDNSLabel() + "." + fqdn
		}
	}

	checkCtx, cancel := context.WithTimeout(ctx, vipReachabilityTimeout)
	defer cancel()
	if err := h.checkReachable(checkCtx, net.JoinHostPort(host, nfsPort)); err != nil {
		klog.Errorf("NFS storage reachability check failed on TCP %s for volume %s", nfsPort, volumeID)
		return status.Error(codes.Unavailable,
			"storage endpoint is not reachable; check network routing and DNS")
	}
	return nil
}

// OnPublishError unmounts a placeholder tmpfs left at targetPath after a failed
// VAST NFS publish. Failures are logged; the vendor's error is what the caller
// returns.
func (h *vastNFSPublishHook) OnPublishError(targetPath string, m mounter) {
	tmpfs, err := m.IsTmpfsMount(targetPath)
	if err != nil {
		klog.Warningf("Checking for a placeholder mount at %s: %v", targetPath, err)
		return
	}
	if !tmpfs {
		return
	}
	if err := m.Unmount(targetPath); err != nil {
		klog.Warningf("Removing placeholder tmpfs at %s: %v", targetPath, err)
		return
	}
	klog.Infof("Removed placeholder tmpfs at %s after a failed publish", targetPath)
}

func dialReachable(ctx context.Context, hostPort string) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", hostPort)
	if err != nil {
		return err
	}
	return conn.Close()
}

func stripHostBrackets(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return strings.TrimSpace(host[1 : len(host)-1])
	}
	return host
}

func randomDNSLabel() string {
	b := make([]byte, vipRandomPrefixLength)
	for i := range b {
		b[i] = vipRandomPrefixAlphabet[rand.IntN(len(vipRandomPrefixAlphabet))]
	}
	return string(b)
}
