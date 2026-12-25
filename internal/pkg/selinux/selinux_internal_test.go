// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package selinux

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/talos/internal/pkg/usermodehelper"
)

func TestLookupFileContextForPersistentOverlays(t *testing.T) {
	t.Parallel()

	testCases := map[string]string{
		"/etc/cni/net.d":                "system_u:object_r:cni_conf_t:s0",
		"/etc/kubernetes/kubeconfig":    "system_u:object_r:k8s_conf_t:s0",
		"/run/lock/iscsi/lock":          "system_u:object_r:iscsi_lock_t:s0",
		"/opt":                          "system_u:object_r:opt_t:s0",
		"/opt/cni/bin":                  "system_u:object_r:cni_plugin_t:s0",
		"/opt/cni/bin/cilium-sysctlfix": "system_u:object_r:cni_plugin_t:s0",
		"/opt/containerd/io.containerd.snapshotter": "system_u:object_r:containerd_plugin_t:s0",
	}

	for path, expected := range testCases {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			context, ok, err := LookupFileContext(path, 0)
			require.NoError(t, err)
			require.True(t, ok, "LookupFileContext(%q) did not match", path)
			assert.Equal(t, expected, context)
		})
	}
}

func TestLookupFileContextForKataHostHelpers(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/usr/local/bin/cloud-hypervisor",
		"/usr/local/bin/qemu-system-x86_64-snp-experimental",
		"/usr/local/libexec/qemu-system-x86_64-snp-experimental",
		"/usr/local/libexec/virtiofsd",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			context, ok, err := LookupFileContext(path, 0)
			require.NoError(t, err)
			require.True(t, ok, "LookupFileContext(%q) did not match", path)
			assert.Equal(t, "system_u:object_r:kata_helper_exec_t:s0", context)
		})
	}
}

func TestLookupFileContextForGvisorHostHelpers(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/usr/local/bin/runsc",
		"/usr/local/bin/gvisor-bin/gvisor_sentry",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			context, ok, err := LookupFileContext(path, 0)
			require.NoError(t, err)
			require.True(t, ok, "LookupFileContext(%q) did not match", path)
			assert.Equal(t, "system_u:object_r:gvisor_helper_exec_t:s0", context)
		})
	}
}

func TestLookupFileContextForKataGuestBootArtifacts(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/usr/local/share/kata-containers/kata-containers-confidential.img",
		"/usr/local/share/kata-containers/vmlinuz-7.2.2-202",
		"/usr/local/share/kata-qemu-snp-experimental/qemu/bios-256k.bin",
		"/usr/local/share/kata-qemu-snp-experimental/qemu/kvmvapic.bin",
		"/usr/local/share/kata-qemu-snp-experimental/qemu/linuxboot_dma.bin",
		"/usr/local/share/kata-qemu-snp-experimental/qemu/efi-virtio.rom",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			context, ok, err := LookupFileContext(path, 0)
			require.NoError(t, err)
			require.True(t, ok, "LookupFileContext(%q) did not match", path)
			assert.Equal(t, "system_u:object_r:kata_guest_image_t:s0", context)
		})
	}

	for _, path := range []string{
		"/usr/local/share/unrelated/host-data",
		"/usr/local/share/kata-containers/vmlinuz-latest",
		"/usr/local/share/kata-containers/vmlinuz-7.2.2-202.backup",
	} {
		context, ok, err := LookupFileContext(path, 0)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, "system_u:object_r:usr_t:s0", context)
	}
}

func TestCiliumRuntimePolicyAllowsKubeletHostPathSetup(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/kubelet.cil")
	require.NoError(t, err)

	assert.Contains(t, string(policy), "(allow kubelet_t cilium_runtime_t (fs_classes (rw)))")
	assert.NotContains(t, string(policy), "(allow kubelet_t pod_containerd_run_t")
}

func TestMDADMRuntimePolicyNamedCreationPreservesDefaults(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/udev.cil")
	require.NoError(t, err)

	// These are source contracts, not proof of either runtime creation order.
	// mdmonitor starts in init_t; a udev mdadm invocation may also create the
	// directory. Only the basename "mdadm" gets the dedicated runtime type.
	var transitions []string

	for line := range strings.Lines(string(policy)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "(typetransition ") && strings.Contains(line, "mdadm_run_t") {
			transitions = append(transitions, line)
		}
	}

	assert.Equal(t, []string{
		`(typetransition init_t run_t dir "mdadm" mdadm_run_t)`,
		`(typetransition udev_t run_t dir "mdadm" mdadm_run_t)`,
	}, transitions)

	for _, class := range []string{"file", "dir", "lnk_file", "chr_file", "blk_file", "fifo_file"} {
		t.Run(class, func(t *testing.T) {
			assert.Contains(t, string(policy), "(typetransition udev_t run_t "+class+" udev_run_t)")
		})
	}

	assert.Contains(t, string(policy), "(allow udev_t run_t (dir (add_name write)))")
}

func TestMDADMRuntimePolicyMapLifecycleAndBoundaries(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/udev.cil")
	require.NoError(t, err)
	boundaries, err := os.ReadFile("policy/selinux/common/runtime-boundaries.cil")
	require.NoError(t, err)

	assert.Contains(t, string(policy), "(type mdadm_run_t)")
	assert.Contains(t, string(policy), "(call system_f (mdadm_run_t))")
	assert.NotContains(t, string(policy), "(call filesystem_f (mdadm_run_t))")
	assert.NotContains(t, string(policy), "(call common_f (mdadm_run_t))")

	var allows []string

	for line := range strings.Lines(string(policy)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "(allow ") && strings.Contains(line, "mdadm_run_t") {
			allows = append(allows, line)
		}
	}

	// Keep explicit directory/regular-file operations, with no fs_classes,
	// executable, device, socket, relabel or unconfined shortcut.
	assert.Equal(t, []string{
		"(allow mdadm_run_t tmpfs_t (filesystem (associate)))",
		"(allow init_t mdadm_run_t (dir (create getattr search open read write add_name remove_name)))",
		"(allow init_t mdadm_run_t (file (create read write open getattr lock rename unlink)))",
		"(allow udev_t mdadm_run_t (dir (create getattr search open read write add_name remove_name)))",
		"(allow udev_t mdadm_run_t (file (create read write open getattr lock rename unlink)))",
	}, allows)

	assert.Contains(t, string(boundaries), "(neverallow udev_t run_t (dir (remove_name)))")
	assert.Contains(t, string(boundaries), "(neverallow pod_t mdadm_run_t (dir (create read open write add_name remove_name)))")
	assert.Contains(t, string(boundaries), "(neverallow pod_t mdadm_run_t (file (create read open write lock rename unlink)))")
}

func TestMDADMRuntimePolicyCompilerFixtures(t *testing.T) {
	t.Parallel()

	// The existing compiler engine proves effective allow/neverallow conflicts.
	// Here bind each new fixture to exactly one intended CIL statement.
	fixtures := map[string]string{
		"require-mdadm-init-directory-create": "(neverallow init_t mdadm_run_t (dir (create)))",
		"require-mdadm-udev-directory-remove": "(neverallow udev_t mdadm_run_t (dir (remove_name)))",
		"require-mdadm-udev-map-create":       "(neverallow udev_t mdadm_run_t (file (create)))",
		"require-mdadm-udev-map-lock":         "(neverallow udev_t mdadm_run_t (file (lock)))",
		"require-mdadm-udev-map-rename":       "(neverallow udev_t mdadm_run_t (file (rename)))",
		"require-mdadm-udev-map-unlink":       "(neverallow udev_t mdadm_run_t (file (unlink)))",
		"require-mdadm-tmpfs-associate":       "(neverallow mdadm_run_t tmpfs_t (filesystem (associate)))",
		"widen-mdadm-generic-run-remove":      "(allow udev_t run_t (dir (remove_name)))",
		"widen-mdadm-pod-map-read":            "(allow pod_t mdadm_run_t (file (read)))",
		"widen-mdadm-pod-map-write":           "(allow pod_t mdadm_run_t (file (write)))",
		"widen-mdadm-pod-directory-remove":    "(allow pod_t mdadm_run_t (dir (remove_name)))",
		"widen-mdadm-state-attribute":         "(typeattributeset common_f mdadm_run_t)",
	}

	for name, statement := range fixtures {
		t.Run(name, func(t *testing.T) {
			fixture, readErr := os.ReadFile(filepath.Join("../../../hack/test/selinux-policy-fixtures", name+".cil"))
			require.NoError(t, readErr)
			assert.Equal(t, statement+"\n", string(fixture))
		})
	}
}

func TestPrivilegedCSIPluginMayMountWithKubeletStateContext(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/kubelet.cil")
	require.NoError(t, err)

	assert.Contains(t, string(policy), "(allow pod_containerd_t kubelet_state_t (filesystem (relabelfrom relabelto)))")
	assert.Contains(t, string(policy), "(allow kubelet_state_t self (filesystem (associate)))")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t unlabeled_t")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t any_f (filesystem")
	assert.NotContains(t, string(policy), "(call filesystem_f (kubelet_state_t))")
}

func TestCiliumDomainMayInstallCNIBinaries(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	assert.Contains(t, string(policy), "(allow cilium_t cni_plugin_t (fs_classes (rw)))")
	assert.Contains(t, string(policy), "(allow cilium_t bpf_t (fs_classes (rw)))")
	assert.Contains(t, string(policy), "(allow cilium_t self (perf_event (all)))")
	assert.Contains(t, string(policy), "(allow cilium_t containerd_p (bpf (prog_run)))")
	assert.Contains(t, string(policy), "(allow pod_containerd_t cilium_t (unix_stream_socket (connectto)))")
	assert.Contains(t, string(policy), "(allow cilium_t run_t (dir (getattr open read search)))")
	assert.Contains(t, string(policy), "(typeattributeset mcs_exempt_p cilium_t)")
}

func TestCiliumPolicyPreservesSandboxNamespaceWithoutGenericPodPrivileges(t *testing.T) {
	t.Parallel()

	cri, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)
	common, err := os.ReadFile("policy/selinux/common/processes.cil")
	require.NoError(t, err)

	assert.Contains(t, string(cri), "(allow cilium_t sandboxd_t (fs_classes (ro)))")
	assert.NotContains(t, string(common), "(allow pod_t sandboxd_t")
	assert.NotContains(t, string(common), "(allow pod_p self (perf_event")
	assert.NotContains(t, string(common), "(allow pod_p bpf_t")
	assert.NotContains(t, string(cri), "(typetransition pod_p run_t")

	// These upstream baseline privileges deliberately remain. The effective
	// negative proof is about pinned BPF objects, perf events and entrypoints,
	// not a false claim that ordinary pods have no BPF or execute permissions.
	assert.Contains(t, string(common), "(allow any_p self (bpf (map_create map_read map_write prog_load prog_run)))")
	assert.Contains(t, string(cri), "(allow pod_p any_f (file (execute execute_no_trans)))")
}

func TestRuntimePortPreservesUpstreamTmpfsAndSandboxLauncherContracts(t *testing.T) {
	t.Parallel()

	cri, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)
	kubelet, err := os.ReadFile("policy/selinux/services/kubelet.cil")
	require.NoError(t, err)
	sandbox, err := os.ReadFile("policy/selinux/services/sandboxd.cil")
	require.NoError(t, err)

	assert.Contains(t, string(cri), "(allow pod_containerd_t cni_conf_t (fs_classes (rw)))")
	assert.Contains(t, string(cri), "(allow cni_conf_t cni_conf_t (filesystem (associate)))")
	assert.Contains(t, string(cri), "(allow pod_containerd_t k8s_conf_t (filesystem (remount)))")
	assert.Contains(t, string(kubelet), "(allow k8s_conf_t k8s_conf_t (filesystem (associate)))")
	assert.Contains(t, string(sandbox), "(call service_p (sandboxd_t init_exec_t))")
	assert.Contains(t, string(sandbox), "(allow sandboxd_t service_p (process (transition signal sigkill)))")
	assert.Contains(t, string(sandbox), "(allow sandboxd_t procfs_t (filesystem (mount remount)))")
	assert.NotContains(t, string(sandbox), "(typeattributeset mcs_exempt_p")
}

func TestOverlayCompositorMayCompleteCNILowerExecuteCheck(t *testing.T) {
	t.Parallel()

	commonPolicy, err := os.ReadFile("policy/selinux/common/processes.cil")
	require.NoError(t, err)
	criPolicy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	// OverlayFS checks the real CRI caller first, then the credential stashed by
	// initramfs when it composed /opt. Preserve 1.14's shared compositor rule.
	assert.Contains(t, string(criPolicy), "(allow pod_containerd_t cni_plugin_t (file (execute_no_trans execute)))")
	assert.Contains(t, string(commonPolicy), "(allow overlay_mounter_p any_f (file (execute)))")
}

func TestCRIContainerdMayDeliverKataShimLogsToTalosSyslogd(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	// Kata shim v2 initializes its required system logger before VM creation.
	// Talos syslogd runs in init_t; keep this edge to datagram delivery only.
	assert.Contains(t, string(policy), "(allow pod_containerd_t init_t (unix_dgram_socket (sendto)))")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t init_t (unix_dgram_socket (all)))")
}

func TestCRIContainerdMayConnectToKataVMMSandboxSocket(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	// The Kata shim supervises the sandbox from pod_containerd_t while the VMM
	// adopts the sandbox pod_p label. Keep the required API-socket edge limited
	// to peer connection; filesystem access is authorized separately.
	assert.Contains(t, string(policy), "(allow pod_containerd_t pod_p (unix_stream_socket (connectto)))")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t pod_p (unix_stream_socket (all)))")
}

func TestCRIContainerdMayConnectToDefaultExtensionServices(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	// Talos runs extension services in either the default or explicitly
	// writeable-sysfs domain. CRI clients still need the peer-domain connect
	// check after the independently labeled socket path is authorized.
	assert.Contains(t, string(policy), "(allow pod_containerd_t extension_service_p (unix_stream_socket (connectto)))")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t system_container_p (unix_stream_socket")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t extension_service_p (unix_stream_socket (all)))")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t extension_service_p (fs_classes")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t extension_service_p (process")
}

func TestISCSIControlPlaneHasDedicatedLockLifecycle(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	// Open-iSCSI opens or creates "lock", links it to "lock.write" while it
	// owns the database, then unlinks "lock.write". Talos pre-creates the
	// directory, so neither CRI nor extension services need write access to the
	// parent var_lock_t tree.
	assert.Contains(t, string(policy), `(filecon "/run/lock/iscsi(/.*)?" any (system_u object_r iscsi_lock_t (systemLow systemLow)))`)
	assert.Contains(t, string(policy), "(allow pod_containerd_t iscsi_lock_t (dir (add_name getattr remove_name search write)))")
	assert.Contains(t, string(policy), "(allow pod_containerd_t iscsi_lock_t (file (create getattr link open read unlink write)))")
	assert.Contains(t, string(policy), "(allow extension_service_p iscsi_lock_t (dir (add_name getattr remove_name search write)))")
	assert.Contains(t, string(policy), "(allow extension_service_p iscsi_lock_t (file (create getattr link open read unlink write)))")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t var_lock_t")
	assert.NotContains(t, string(policy), "(allow extension_service_p var_lock_t")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t iscsi_lock_t (fs_classes")
	assert.NotContains(t, string(policy), "(allow extension_service_p iscsi_lock_t (fs_classes")
	assert.NotContains(t, string(policy), "(allow pod_p iscsi_lock_t")
}

func TestWriteableSysfsExtensionDomainIsOptIn(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/system-containerd.cil")
	require.NoError(t, err)

	assert.Contains(t, string(policy), "(type writeable_sysfs_container_t)")
	assert.Contains(t, string(policy), "(typeattributeset extension_service_p unconfined_container_t)")
	assert.Contains(t, string(policy), "(typeattributeset extension_service_p writeable_sysfs_container_t)")
	assert.Contains(t, string(policy), "(allow writeable_sysfs_container_t sysfs_t (fs_classes (rw)))")
	assert.NotContains(t, string(policy), "(allow unconfined_container_t sysfs_t (fs_classes (rw)))")
	assert.NotContains(t, string(policy), "(allow extension_service_p sysfs_t (fs_classes (rw)))")
}

func TestCRIContainerdMayOpenItsNamedKataTAP(t *testing.T) {
	t.Parallel()

	criPolicy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)
	networkPolicy, err := os.ReadFile("policy/selinux/common/network.cil")
	require.NoError(t, err)

	// Linux's selinux_tun_dev_open hook checks both permissions while moving an
	// existing TUN security SID to the current caller, including a self-relabel.
	assert.Contains(t, string(criPolicy), "(allow pod_containerd_t self (tun_socket (relabelfrom relabelto)))")
	assert.NotContains(t, string(criPolicy), "(allow pod_p self (tun_socket")
	assert.NotContains(t, string(criPolicy), "(allow any_p any_p (tun_socket (relabelfrom")
	assert.NotContains(t, string(networkPolicy), "relabelfrom")
	assert.NotContains(t, string(networkPolicy), "relabelto")
}

func TestHostAgentDomainsHaveBoundedReadOnlyIntrospection(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	// containerd v2 clears an explicit process label for privileged CRI
	// sandboxes. Those trusted host agents inherit pod_containerd_t, which may
	// inspect process metadata but receives no process or write permission.
	assert.Contains(t, string(policy), "(allow pod_containerd_t any_p (dir (getattr open read search)))")
	assert.Contains(t, string(policy), "(allow pod_containerd_t any_p (file (getattr open read)))")
	assert.Contains(t, string(policy), "(allow pod_containerd_t any_p (lnk_file (getattr read)))")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t any_p (process")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t any_p (fs_classes (rw)))")

	// Non-privileged node-exporter receives its own explicitly selected domain.
	// Generic pod_t must not inherit either host-process or udev access.
	assert.Contains(t, string(policy), "(type node_exporter_t)")
	assert.Contains(t, string(policy), "(call pod_p (node_exporter_t))")
	assert.Contains(t, string(policy), "(allow node_exporter_t init_t (dir (getattr open read search)))")
	assert.Contains(t, string(policy), "(allow node_exporter_t init_t (file (getattr open read)))")
	assert.Contains(t, string(policy), "(allow node_exporter_t init_t (lnk_file (getattr read)))")
	assert.Contains(t, string(policy), "(allow node_exporter_t udev_run_t (file (getattr open read)))")
	assert.NotContains(t, string(policy), "(allow pod_t udev_run_t")
	assert.NotContains(t, string(policy), "(dontaudit pod_containerd_t any_p")
	assert.NotContains(t, string(policy), "(dontaudit node_exporter_t")
}

func TestPrivilegedLonghornV1HasBoundedScsiTimeoutAccess(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	// containerd clears explicit labels for privileged CRI containers, so the
	// Longhorn V1 instance manager inherits pod_containerd_t when it writes the
	// SCSI command timeout. Keep this to the two observed sysfs write checks.
	var sysfsRules []string

	for line := range strings.Lines(string(policy)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "(allow pod_containerd_t sysfs_t ") {
			sysfsRules = append(sysfsRules, line)
		}
	}

	assert.Equal(t, []string{
		"(allow pod_containerd_t sysfs_t (dir (write)))",
		"(allow pod_containerd_t sysfs_t (file (write)))",
	}, sysfsRules)
}

func TestFalcoDomainHasBoundedLeastPrivilegedHostObserverAccess(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	assert.Contains(t, string(policy), "(type falco_t)")
	assert.Contains(t, string(policy), "(call pod_p (falco_t))")
	assert.Contains(t, string(policy), "(typeattributeset mcs_exempt_p falco_t)")
	assert.Contains(t, string(policy), "(allow falco_t any_p (dir (getattr open read search)))")
	assert.Contains(t, string(policy), "(allow falco_t any_p (file (getattr open read)))")
	assert.Contains(t, string(policy), "(allow falco_t any_p (lnk_file (getattr read)))")
	assert.Contains(t, string(policy), "(allow falco_t any_p (unix_stream_socket (getattr)))")
	assert.Contains(t, string(policy), "(allow falco_t any_p (unix_dgram_socket (getattr)))")
	assert.Contains(t, string(policy), "(allow falco_t any_p (fifo_file (getattr)))")
	assert.Contains(t, string(policy), "(allow falco_t self (perf_event (all)))")
	assert.Contains(t, string(policy), "(allow falco_t tracefs_t (dir (getattr open read search)))")
	assert.Contains(t, string(policy), "(allow falco_t tracefs_t (file (getattr open read)))")
	assert.Contains(t, string(policy), "(allow falco_t pod_containerd_socket_t (sock_file (write)))")
	assert.Contains(t, string(policy), "(allow falco_t pod_containerd_t (unix_stream_socket (connectto)))")
	assert.NotContains(t, string(policy), "(allow falco_t any_p (process")
	assert.NotContains(t, string(policy), "(allow falco_t any_p (fs_classes (rw)))")
	assert.NotContains(t, string(policy), "(allow falco_t any_p (unix_stream_socket (all)))")
	assert.NotContains(t, string(policy), "(allow falco_t any_p (unix_dgram_socket (all)))")
	assert.NotContains(t, string(policy), "(allow falco_t tracefs_t (fs_classes (rw)))")
	assert.NotContains(t, string(policy), "(allow falco_t debugfs_t")
	assert.NotContains(t, string(policy), "(allow falco_t sys_containerd_socket_t")
	assert.NotContains(t, string(policy), "(allow falco_t sys_containerd_t")
	assert.NotContains(t, string(policy), "(dontaudit falco_t")
}

func TestKataPodDomainHasOnlyDedicatedHostHelperEntrypoints(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	for _, path := range []string{
		"/usr/local/bin/cloud-hypervisor",
		"/usr/local/bin/qemu-system-x86_64-snp-experimental",
		"/usr/local/libexec/qemu-system-x86_64-snp-experimental",
		"/usr/local/libexec/virtiofsd",
	} {
		assert.Contains(t, string(policy), `(filecon "`+path+`" file kata_helper_exec_t)`)
	}

	assert.Contains(t, string(policy), "(allow pod_containerd_t kata_helper_exec_t (file (execute_no_trans execute)))")
	assert.Contains(t, string(policy), "(allow pod_t kata_helper_exec_t (file (entrypoint execute)))")
	assert.NotContains(t, string(policy), "(allow pod_p bin_exec_t (file (entrypoint")
	assert.NotContains(t, string(policy), "(allow pod_t bin_exec_t (file (entrypoint")
}

func TestGvisorPodDomainHasOnlyDedicatedHostHelperEntrypoints(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	for _, path := range []string{
		"/usr/local/bin/runsc",
		"/usr/local/bin/gvisor-bin/.*",
	} {
		assert.Contains(t, string(policy), `(filecon "`+path+`" file gvisor_helper_exec_t)`)
	}

	assert.Contains(t, string(policy), "(allow pod_containerd_t gvisor_helper_exec_t (file (execute_no_trans execute)))")
	assert.Contains(t, string(policy), "(allow pod_t gvisor_helper_exec_t (file (entrypoint execute execute_no_trans)))")
	assert.Contains(t, string(policy), "(allow pod_t pod_containerd_t (anon_inode (read write)))")
	assert.Contains(t, string(policy), "(allow pod_t self (process (ptrace)))")
	assert.NotContains(t, string(policy), "(allow pod_p bin_exec_t (file (entrypoint")
	assert.NotContains(t, string(policy), "(allow pod_t bin_exec_t (file (entrypoint")
	assert.NotContains(t, string(policy), "(allow pod_p pod_containerd_t (anon_inode")
	assert.NotContains(t, string(policy), "(allow pod_p self (process (ptrace")
}

func TestMetalWorkerPodDomainHasBoundedUffdIoctl(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	assert.Contains(t, string(policy), "(type metal_worker_t)")
	assert.Contains(t, string(policy), "(call pod_p (metal_worker_t))")
	assert.Contains(t, string(policy), "(allow metal_worker_t self (anon_inode (ioctl)))")
	assert.Contains(t, string(policy), "(allow metal_worker_t self (io_uring (allowed)))")
	assert.NotContains(t, string(policy), "(typeattributeset mcs_exempt_p metal_worker_t)")
	assert.NotContains(t, string(policy), "(allow pod_p self (anon_inode (ioctl")
	assert.NotContains(t, string(policy), "(allow pod_t self (anon_inode (ioctl")

	boundaries, err := os.ReadFile("policy/selinux/common/runtime-boundaries.cil")
	require.NoError(t, err)

	assert.Contains(t, string(boundaries), "(neverallow pod_t self (anon_inode (ioctl)))")
	assert.Contains(t, string(boundaries), "(typeattributeset mcs_constrained_runtime_p (pod_t metal_worker_t node_exporter_t sandboxd_t))")
}

func TestKataPodDomainsMayStartHostSandboxHelpers(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	// Ordinary Kata sandboxes launch the VMM under the MCS-scoped pod_t label;
	// privileged sandboxes leave it in pod_containerd_t. These are the bounded
	// startup edges observed across both enforcing paths.
	assert.Contains(t, string(policy), "(allow pod_t pod_containerd_t (unix_stream_socket (read write accept connectto getattr getopt listen shutdown)))")
	assert.Contains(t, string(policy), "(allow pod_t init_t (unix_dgram_socket (sendto)))")
	assert.Contains(t, string(policy), "(allow pod_t rootfs_t (dir (read open mounton)))")
	assert.Contains(t, string(policy), "(allow pod_t pod_containerd_socket_t (sock_file (write unlink)))")
	assert.Contains(t, string(policy), `(filecon "/usr/local/share/kata-containers/kata-containers-coco-extension.img" file kata_guest_image_t)`)
	assert.Contains(t, string(policy), `(filecon "/usr/local/share/kata-containers/kata-containers-confidential.img" file kata_guest_image_t)`)
	assert.Contains(t, string(policy), `(filecon "/usr/local/share/kata-containers/kata-containers.img" file kata_guest_image_t)`)
	assert.Contains(t, string(policy), `(filecon "/usr/local/share/kata-containers/vmlinux.container" file kata_guest_image_t)`)
	assert.Contains(t, string(policy), `(filecon "/usr/local/share/kata-containers/vmlinuz.container" file kata_guest_image_t)`)
	assert.Contains(t, string(policy), `(filecon "/usr/local/share/kata-containers/vmlinuz-[0-9]+([.][0-9]+)*-[0-9]+" file kata_guest_image_t)`)
	assert.Contains(t, string(policy), `(filecon "/usr/local/share/kata-qemu-snp-experimental/qemu/.*" file kata_guest_image_t)`)
	assert.Contains(t, string(policy), `(filecon "/usr/local/share/ovmf/AMDSEV.fd" file kata_guest_image_t)`)
	assert.Contains(t, string(policy), "(allow pod_t kata_guest_image_t (file (read open lock)))")
	assert.Contains(t, string(policy), "(allow pod_t self (io_uring (allowed)))")
	assert.Contains(t, string(policy), "(allow pod_containerd_t self (io_uring (allowed)))")
	assert.NotContains(t, string(policy), "(allow pod_p pod_containerd_t (unix_stream_socket")
	assert.NotContains(t, string(policy), "(allow pod_t pod_containerd_t (unix_stream_socket (all)))")
	assert.NotContains(t, string(policy), "(allow pod_t init_t (unix_dgram_socket (all)))")
	assert.NotContains(t, string(policy), "(allow pod_t rootfs_t (fs_classes")
	assert.NotContains(t, string(policy), "(allow pod_t pod_containerd_socket_t (sock_file (all)))")
	assert.NotContains(t, string(policy), "(allow pod_t usr_t")
	assert.NotContains(t, string(policy), "(allow pod_p usr_t")
	assert.NotContains(t, string(policy), "(allow pod_p self (io_uring")
	assert.NotContains(t, string(policy), "(allow pod_containerd_t self (io_uring (all)))")
}

func TestSELinuxIOUringClassMatchesLinux618(t *testing.T) {
	t.Parallel()

	classes, err := os.ReadFile("policy/selinux/immutable/classes.cil")
	require.NoError(t, err)

	// Linux v6.18 appends the setup authorization after the three existing
	// io_uring permissions. Permission ordering is a kernel-policy ABI.
	assert.Contains(t, string(classes), "(class io_uring (override_creds sqpoll cmd allowed))")
}

func TestCRIContainerdMaySetPodOverlayMountContext(t *testing.T) {
	t.Parallel()

	policy, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)

	assert.Contains(t, string(policy), "(allow pod_containerd_t fs_t (fs_classes (relabelfrom)))")
	assert.Contains(t, string(policy), "(allow pod_containerd_t tmpfs_t (fs_classes (relabelfrom)))")
	assert.Contains(t, string(policy), "(allow pod_containerd_t devpts_t (fs_classes (relabelfrom)))")
	assert.Contains(t, string(policy), "(allow pod_containerd_t ephemeral_t (fs_classes (relabelfrom relabelto)))")
	assert.Contains(t, string(policy), "(allow ephemeral_t tmpfs_t (filesystem (associate)))")
	assert.Contains(t, string(policy), "(allow ephemeral_t devpts_t (filesystem (associate)))")
	assert.NotContains(t, string(policy), "(typetransition pod_containerd_t ephemeral_t process pod_t)")
	assert.NotContains(t, string(policy), "(typetransition pod_containerd_t containerd_state_t process pod_t)")
	assert.Contains(t, string(policy), "(allow pod_containerd_t ephemeral_t (file (execute execute_no_trans)))")
	assert.Contains(t, string(policy), "(allow pod_p ephemeral_t (file (entrypoint execute)))")
	assert.Contains(t, string(policy), "(typeattributeset mcs_exempt_p pod_containerd_t)")

	machinedPolicy, err := os.ReadFile("policy/selinux/services/machined.cil")
	require.NoError(t, err)
	assert.Contains(t, string(machinedPolicy), "(typeattributeset mcs_exempt_p init_t)")

	kubeletPolicy, err := os.ReadFile("policy/selinux/services/kubelet.cil")
	require.NoError(t, err)
	assert.Contains(t, string(kubeletPolicy), "(typeattributeset mcs_exempt_p kubelet_t)")
}

func TestCRIContainerLabelsHaveUpstreamMCSRange(t *testing.T) {
	t.Parallel()

	mcs, err := os.ReadFile("policy/selinux/common/mcs.cil")
	require.NoError(t, err)
	roles, err := os.ReadFile("policy/selinux/immutable/roles.cil")
	require.NoError(t, err)

	assert.Contains(t, string(mcs), "(category c0)")
	assert.Contains(t, string(mcs), "(category c1023)")
	assert.Contains(t, string(mcs), "(sensitivitycategory s0 (range c0 c1023))")
	assert.Contains(t, string(mcs), "(level systemHigh (s0 (range c0 c1023)))")
	assert.Contains(t, string(roles), "(userrange system_u (systemLow systemHigh))")
}

func TestRestoreFileContextsRepairsStaleOverlayWithoutFollowingSymlinks(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cniDir := filepath.Join(root, "cni", "bin")
	cniBinary := filepath.Join(cniDir, "cilium-sysctlfix")
	containerdDir := filepath.Join(root, "containerd")
	containerdPlugin := filepath.Join(containerdDir, "containerd-nydus-grpc")
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside")
	symlink := filepath.Join(root, "link")

	for _, dir := range []string{cniDir, containerdDir} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}

	for _, file := range []string{cniBinary, containerdPlugin, outsideFile} {
		require.NoError(t, os.WriteFile(file, []byte("test"), 0o600))
	}

	require.NoError(t, os.Symlink(outsideDir, symlink))

	seenModes := map[string]fs.FileMode{}
	labels := map[string]string{}

	for _, path := range []string{
		root,
		filepath.Dir(cniDir),
		cniDir,
		cniBinary,
		containerdDir,
		containerdPlugin,
		symlink,
	} {
		labels[path] = "system_u:object_r:unlabeled_t:s0"
	}

	err := restoreFileContexts(
		root,
		func(path string, mode fs.FileMode) (string, bool, error) {
			seenModes[path] = mode

			relativePath, err := filepath.Rel(root, path)
			if err != nil {
				return "", false, err
			}

			policyPath := "/opt"
			if relativePath != "." {
				policyPath = filepath.Join(policyPath, relativePath)
			}

			return LookupFileContext(policyPath, mode)
		},
		func(path, label string, _ ...string) error {
			labels[path] = label

			return nil
		},
	)
	require.NoError(t, err)

	expectedLabels := map[string]string{
		root:                 "system_u:object_r:opt_t:s0",
		filepath.Dir(cniDir): "system_u:object_r:cni_plugin_t:s0",
		cniDir:               "system_u:object_r:cni_plugin_t:s0",
		cniBinary:            "system_u:object_r:cni_plugin_t:s0",
		containerdDir:        "system_u:object_r:containerd_plugin_t:s0",
		containerdPlugin:     "system_u:object_r:containerd_plugin_t:s0",
		symlink:              "system_u:object_r:opt_t:s0",
	}

	for path, expected := range expectedLabels {
		assert.Equal(t, expected, labels[path], "label for %q", path)
	}

	assert.NotContains(t, seenModes, outsideFile, "walk followed symlink")
	assert.NotZero(t, seenModes[symlink]&fs.ModeSymlink, "symlink mode = %v, want ModeSymlink", seenModes[symlink])
}

func TestRestoreFileContextsWrapsErrors(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sentinel := errors.New("sentinel")

	err := restoreFileContexts(
		root,
		func(string, fs.FileMode) (string, bool, error) {
			return "canonical", true, nil
		},
		func(string, string, ...string) error {
			return sentinel
		},
	)

	require.ErrorIs(t, err, sentinel)
	assert.ErrorContains(t, err, root)
}

// The kernel's static usermode helper domain is reachable from containers
// through request_module: it ships enforcing, with no type attribute, named
// as machined's argv[0] guard names it.
func TestUsermodeHelperDomainShipsEnforcingWithoutAttributes(t *testing.T) {
	t.Parallel()

	permissive := regexp.MustCompile(`\(typepermissive\s+usermodehelper_t\s*\)`)
	attribute := regexp.MustCompile(`\(typeattributeset\s+\S+\s+[^)]*\busermodehelper_t\b`)
	declared := 0

	require.NoError(t, filepath.WalkDir("policy/selinux", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".cil" {
			return err
		}

		source, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}

		assert.False(t, permissive.Match(source), "%s makes usermodehelper_t permissive", path)
		assert.False(t, attribute.Match(source), "%s gives usermodehelper_t a type attribute", path)
		declared += strings.Count(string(source), "(type usermodehelper_t)")

		return nil
	}))

	assert.Equal(t, 1, declared)
	assert.Equal(t, "usermodehelper_t", usermodehelper.Domain)
}

func TestUsermodeHelperCompilerFixtures(t *testing.T) {
	t.Parallel()

	fixtures := map[string]string{
		"require-falco-usermodehelper-proc-open":   "(neverallow falco_t usermodehelper_t (dir (open)))",
		"require-falco-usermodehelper-proc-read":   "(neverallow falco_t usermodehelper_t (dir (read)))",
		"require-usermodehelper-entrypoint":        "(neverallow usermodehelper_t init_exec_t (file (entrypoint)))",
		"require-usermodehelper-kernel-execute":    "(neverallow kernel_t init_exec_t (file (execute)))",
		"require-usermodehelper-kernel-transition": "(neverallow kernel_t usermodehelper_t (process (transition)))",
		"require-usermodehelper-machined-connect":  "(neverallow usermodehelper_t init_t (unix_stream_socket (connectto)))",
		"require-usermodehelper-module-load":       "(neverallow usermodehelper_t module_t (system (module_load)))",
		"widen-usermodehelper-capability":          "(allow usermodehelper_t self (capability (sys_admin)))",
		"widen-usermodehelper-init-transition":     "(allow usermodehelper_t init_t (process (transition)))",
		"widen-usermodehelper-module-write":        "(allow usermodehelper_t module_t (file (write)))",
		"widen-usermodehelper-netlink-socket":      "(allow usermodehelper_t self (netlink_route_socket (create)))",
		"widen-usermodehelper-other-connect":       "(allow usermodehelper_t pod_containerd_t (unix_stream_socket (connectto)))",
		"widen-usermodehelper-other-entrypoint":    "(allow usermodehelper_t bin_exec_t (file (entrypoint)))",
		"widen-usermodehelper-pod-attribute":       "(typeattributeset pod_p usermodehelper_t)",
		"widen-usermodehelper-pod-transition":      "(allow pod_t usermodehelper_t (process (transition)))",
		"widen-usermodehelper-tcp-socket":          "(allow usermodehelper_t self (tcp_socket (create)))",
	}

	for name, statement := range fixtures {
		t.Run(name, func(t *testing.T) {
			fixture, readErr := os.ReadFile(filepath.Join("../../../hack/test/selinux-policy-fixtures", name+".cil"))
			require.NoError(t, readErr)
			assert.Equal(t, statement+"\n", string(fixture))
		})
	}
}

// Falco may read a helper's /proc entries and nothing more: no process access,
// and no rule that hides what it is denied.
func TestFalcoReadsTheUsermodeHelperOnly(t *testing.T) {
	t.Parallel()

	statement := regexp.MustCompile(`\((allow|dontaudit)\s+falco_t\s+usermodehelper_t\s[^\n]*`)

	var found []string

	require.NoError(t, filepath.WalkDir("policy/selinux", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".cil" {
			return err
		}

		source, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}

		found = append(found, statement.FindAllString(string(source), -1)...)

		return nil
	}))

	assert.ElementsMatch(t, []string{
		"(allow falco_t usermodehelper_t (dir (search getattr open read)))",
		"(allow falco_t usermodehelper_t (file (open read getattr)))",
		"(allow falco_t usermodehelper_t (lnk_file (read getattr)))",
	}, found)
}

// Blockfile mounts set the loop worker's scheduling from containerd: the denial
// stays out of the log, and a neverallow with its widening fixture keeps it
// from ever becoming an allow.
func TestContainerdLoopWorkerSetschedIsDeniedQuietly(t *testing.T) {
	t.Parallel()

	cri, err := os.ReadFile("policy/selinux/services/cri.cil")
	require.NoError(t, err)
	assert.Contains(t, string(cri), "(dontaudit pod_containerd_t kernel_t (process (setsched)))")

	boundaries, err := os.ReadFile("policy/selinux/common/runtime-boundaries.cil")
	require.NoError(t, err)
	assert.Contains(t, string(boundaries), "(neverallow pod_containerd_t kernel_t (process (setsched)))")

	fixture, err := os.ReadFile("../../../hack/test/selinux-policy-fixtures/widen-containerd-kernel-setsched.cil")
	require.NoError(t, err)
	assert.Equal(t, "(allow pod_containerd_t kernel_t (process (setsched)))\n", string(fixture))
}
