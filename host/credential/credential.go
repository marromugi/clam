// Package credential finds the secrets a sandbox's gateway adds to requests:
// in clam's environment, else kept in the keychain, else asked for.
package credential

// Key is a secret, and where it is looked for.
type Key struct {
	Env  string // the variable that may hold it
	What string // what it is, for the user
	Name string // what the keychain keeps it as
}

// Keys is where keys come from, in this order.
type Keys struct {
	Getenv func(string) string
	Kept   func(name string) (string, error)
	Ask    func(Key) (string, error)
}

// Get returns k. One that is not needed is not asked for, and may be "".
func (ks Keys) Get(k Key, needed bool) (string, error) {
	if v := ks.Getenv(k.Env); v != "" {
		return v, nil
	}
	if v, err := ks.Kept(k.Name); v != "" || err != nil {
		return v, err
	}
	if !needed {
		return "", nil
	}
	return ks.Ask(k)
}
