package container

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// publicKeys runs the ssh container's public-keys script with only env set.
func publicKeys(t *testing.T, env ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command("sh", "ssh/public-keys")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir()}, env...)
	var out, errs strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errs
	err = cmd.Run()
	return out.String(), errs.String(), err
}

// newKey makes a key pair and returns the public line and the private file.
func newKey(t *testing.T, comment string) (public, private string) {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	f := filepath.Join(t.TempDir(), "k")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", comment, "-f", f).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	pub, err := os.ReadFile(f + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	priv, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(pub)), string(priv)
}

func TestPublicKeysFromEveryVariable(t *testing.T) {
	a, _ := newKey(t, "a b")
	b, _ := newKey(t, "b")
	c, _ := newKey(t, "c")
	d, _ := newKey(t, "d")
	e, _ := newKey(t, "e")
	out, errs, err := publicKeys(t,
		"SSH_PUBLIC_KEY="+a,
		"SSH_PUBLIC_KEY_2="+b+"\r\n\n# a note\n"+c+"\n",
		"SSH_PUBLIC_KEY_LAPTOP=restrict,from=\"10.0.0.0/8\" "+d,
		"SSH_PUBLIC_KEY_EMPTY=",
		"AUTHORIZED_KEYS="+e,
		"MY_SSH_PUBLIC_KEY=not read")
	if err != nil {
		t.Fatalf("%v: %s", err, errs)
	}
	if want := strings.Join([]string{e, a, b, c, `restrict,from="10.0.0.0/8" ` + d}, "\n") + "\n"; out != want {
		t.Errorf("keys:\n%swant:\n%s", out, want)
	}
}

func TestPublicKeysRefusesWhatIsNotOne(t *testing.T) {
	good, private := newKey(t, "a")
	for name, tc := range map[string]struct {
		env  []string
		want string
	}{
		"none":          {nil, "no key: set SSH_PUBLIC_KEY"},
		"empty":         {[]string{"SSH_PUBLIC_KEY="}, "no key: set SSH_PUBLIC_KEY"},
		"broken line":   {[]string{"SSH_PUBLIC_KEY=" + good, "SSH_PUBLIC_KEY_2=" + good + "\nssh-ed25519 AAAAbroken"}, "SSH_PUBLIC_KEY_2: line 2 is not a public key"},
		"private key":   {[]string{"SSH_PUBLIC_KEY=" + private}, "SSH_PUBLIC_KEY: line 1 is not a public key"},
		"two on a line": {[]string{"SSH_PUBLIC_KEY=" + good + " " + good}, "SSH_PUBLIC_KEY: line 1 has two keys"},
		"a list item":   {[]string{"SSH_PUBLIC_KEY=- " + good}, "SSH_PUBLIC_KEY: line 1 is not a public key"},
		"quoted":        {[]string{"SSH_PUBLIC_KEY='" + good + "'"}, "SSH_PUBLIC_KEY: line 1 is not a public key"},
		"a command":     {[]string{"SSH_PUBLIC_KEY=$(echo ran >&2)"}, "SSH_PUBLIC_KEY: line 1 is not a public key"},
	} {
		t.Run(name, func(t *testing.T) {
			_, errs, err := publicKeys(t, tc.env...)
			if err == nil || !strings.Contains(errs, tc.want) {
				t.Errorf("err=%v stderr=%q, want %q", err, errs, tc.want)
			}
			if strings.Contains(errs, "AAAAbroken") || strings.Contains(errs, "PRIVATE") || strings.Contains(errs, "ran\n") {
				t.Errorf("the value shows in the error: %q", errs)
			}
		})
	}
}
