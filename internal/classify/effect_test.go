package classify

import "testing"

func TestEffects(t *testing.T) {
	cases := []struct{ cmd, kind, host, target string }{
		{"ssh -p 22 op@example.invalid 'sudo bash -lc \"mkfs.ext4 /dev/vdb1\"'", Erase, "example.invalid", "/dev/vdb1"},
		{"mdadm --grow /dev/md1 --level=5", Reshape, "", "/dev/md1"},
		{"sudo wipefs --all /dev/vdb", Erase, "", "/dev/vdb"},
		{"lvs && sudo lvremove -y /dev/vg/a", Erase, "", "/dev/vg/a"},
		{"ssh db 'mdadm --detail /dev/md1 && lvconvert --type raid5 /dev/vg/x'", Reshape, "db", "/dev/vg/x"},
		{"sh <<'EOF'\nmkfs.xfs /dev/vdb\nEOF", Erase, "", "/dev/vdb"},
		{"dd if=file of=/dev/sda", Erase, "", "/dev/sda"},
		{"kubectl delete namespace n", Erase, "", "n"},
		{"ssh db 'systemctl stop web'", Disrupt, "db", "web"},
		{"terraform apply", Charge, "", "infrastructure"},
		{"scp build.zip example.invalid:/pub/", Publish, "", "example.invalid:/pub/"},
		{"psql -c 'TRUNCATE TABLE app'", Database, "", "app"},
	}
	for _, tt := range cases {
		t.Run(tt.cmd, func(t *testing.T) {
			got := Effects(tt.cmd)
			if len(got) != 1 || got[0].Kind != tt.kind || got[0].Host != tt.host || got[0].Target != tt.target {
				t.Fatalf("got %+v", got)
			}
		})
	}
	for _, cmd := range []string{"mdadm --detail /dev/md0", "wipefs /dev/vdb", "lvdisplay vg/vol", "ssh fixture 'lvs'", "cat <<'EOF'\nmkfs.xfs /dev/vdb\nEOF", "echo 'lvremove /dev/vg/a'", "kubectl delete pod p --dry-run=client", "git push --dry-run", "terraform plan", "psql -c 'select count(*) from app'", "dd if=/dev/zero of=/dev/null"} {
		if e := Effects(cmd); len(e) > 0 {
			t.Errorf("%s produced %+v", cmd, e)
		}
	}
}
