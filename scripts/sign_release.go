//go:build ignore

// Offline signing utility. Private bytes never pass through stdout or arguments.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

func check(e error) {
	if e != nil {
		log.Fatal(e)
	}
}
func exclusive(path string, data []byte) {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	check(e)
	_, e = f.Write(data)
	check(e)
	check(f.Sync())
	check(f.Close())
}
func main() {
	create := flag.Bool("keygen", false, "create offline key once")
	file := flag.String("manifest", "", "manifest path to sign")
	flag.Parse()
	home, e := os.UserHomeDir()
	check(e)
	dir := filepath.Join(home, ".localai-studio-release")
	if *create {
		check(os.Mkdir(dir, 0700))
	}
	st, e := os.Lstat(dir)
	check(e)
	if !st.IsDir() || st.Mode().Perm() != 0700 {
		log.Fatal("require private directory 0700")
	}
	key := filepath.Join(dir, "release.ed25519")
	if *create {
		_, priv, e := ed25519.GenerateKey(rand.Reader)
		check(e)
		exclusive(key, priv.Seed())
	}
	st, e = os.Lstat(key)
	check(e)
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() != 32 {
		log.Fatal("invalid signing key file or permissions")
	}
	seed, e := os.ReadFile(key)
	check(e)
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	if *file != "" {
		b, e := os.ReadFile(*file)
		check(e)
		sig := ed25519.Sign(priv, b)
		if !ed25519.Verify(pub, b, sig) {
			log.Fatal("signature failed")
		}
		exclusive(*file+".sig", []byte(hex.EncodeToString(sig)+"\n"))
	}
	fmt.Println(hex.EncodeToString(pub))
}
