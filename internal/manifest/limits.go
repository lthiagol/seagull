package manifest

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Limits for the files of an app: a few hundred bytes of variables that name each
// other could otherwise expand to more than the memory.
const (
	maxFileBytes     = 1 << 20   // a compose or .env file
	maxExpandedBytes = 16 << 20  // what the values of one file expand to
	maxExprDepth     = 100       // variable expressions inside each other
	maxMappingKeys   = 1_000     // the decoder compares each key with all others
	maxFilePorts     = 50_000    // of all services, those that an alias repeats too
	maxDefBytes      = 256 << 20 // what is digested of the top-level definitions, once per service that uses them
)

// limitError says which limit a file is over.
type limitError string

func (e limitError) Error() string { return string(e) }

const (
	errFileSize     = limitError("the file is larger than 1 MiB")
	errExpandedSize = limitError("the file is too large: over 16 MiB with its variables and aliases written out")
	errExprDepth    = limitError("more than 100 variable expressions inside each other")
	errMappingKeys  = limitError("a mapping with more than 1000 keys")
	errFilePorts    = limitError("more than 50000 published ports in all services")
	errDefBytes     = limitError("the networks, configs and secrets that the services use are too large: over 256 MiB, counted for each service")
)

// readFile reads a file up to maxFileBytes; a larger one is an error.
func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err == nil && len(data) > maxFileBytes {
		err = errFileSize
	}
	return data, err
}

// expansion expands the variables of one file. left is how many bytes it may
// still write; the text of an expression inside another counts at each level.
type expansion struct {
	env  map[string]string
	left int
}

func newExpansion(env map[string]string) *expansion {
	return &expansion{env: env, left: maxExpandedBytes}
}

func (x *expansion) write(b *strings.Builder, s string) error {
	if len(s) > x.left {
		return errExpandedSize
	}
	x.left -= len(s)
	b.WriteString(s)
	return nil
}

// nodeBytes is about what a decoded value takes besides its text.
const nodeBytes = 16

// checkWritten checks what a file whose variables are expanded makes the decoder
// do: how much its aliases repeat, which it writes out again for each one, and how
// many keys its mappings have.
func (x *expansion) checkWritten(root *yaml.Node) error {
	return x.chargeAliases(root, map[*yaml.Node]int{})
}

// CheckLimits is the check of a compose file whose variables stay as they are, for
// a caller that decodes it itself. A file that is not YAML passes: its decoder
// says what is wrong with it.
func CheckLimits(data []byte) error {
	if len(data) > maxFileBytes {
		return fmt.Errorf("compose: %w", errFileSize)
	}
	var root yaml.Node
	if yaml.Unmarshal(data, &root) != nil {
		return nil
	}
	return newExpansion(nil).checkWritten(&root)
}

// chargeAliases takes the size of what each alias below n stands for from the
// budget, and refuses a mapping with too many keys. sizes is what writtenSize
// found so far.
func (x *expansion) chargeAliases(n *yaml.Node, sizes map[*yaml.Node]int) error {
	if n.Kind == yaml.MappingNode && len(n.Content)/2 > maxMappingKeys {
		return fmt.Errorf("compose: line %d: %w", n.Line, errMappingKeys)
	}
	if n.Kind == yaml.AliasNode {
		size, err := writtenSize(n.Alias, sizes)
		if err == nil && size > x.left {
			err = errExpandedSize
		}
		if err != nil {
			return fmt.Errorf("compose: line %d: %w", n.Line, err)
		}
		x.left -= size
		return nil
	}
	for _, c := range n.Content {
		if err := x.chargeAliases(c, sizes); err != nil {
			return err
		}
	}
	return nil
}

// writtenSize is the size of n with every alias in it written out, or
// maxExpandedBytes+1 when it is more than that. Comments count: the compose view
// writes them out too. sizes keeps the result of each list and mapping, so each is
// read once; -1 marks one that is being read, and meeting it again is a cycle.
func writtenSize(n *yaml.Node, sizes map[*yaml.Node]int) (int, error) {
	own := nodeBytes + len(n.HeadComment) + len(n.LineComment) + len(n.FootComment)
	switch n.Kind {
	case yaml.ScalarNode:
		return own + len(n.Value), nil
	case yaml.AliasNode:
		return writtenSize(n.Alias, sizes)
	}
	if size, ok := sizes[n]; ok {
		if size < 0 {
			return 0, errors.New("an anchor contains an alias of itself")
		}
		return size, nil
	}
	sizes[n] = -1
	total := own
	for _, c := range n.Content {
		size, err := writtenSize(c, sizes)
		if err != nil {
			return 0, err
		}
		total = min(total+size, maxExpandedBytes+1)
	}
	sizes[n] = total
	return total, nil
}

// checkPorts refuses services with too many ports, before any port is built.
func checkPorts(services map[string]composeService) error {
	all := 0
	for name := range services {
		if all += services[name].Ports.count(); all > maxFilePorts {
			return fmt.Errorf("parse compose: %w", errFilePorts)
		}
	}
	return nil
}
