// Command refresh-trusted-root updates the embedded public Sigstore trust root before a
// release. The TUF client authenticates the target before replacing the checked-in file.
package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := tuf.New(tuf.DefaultOptions().WithContext(ctx).WithDisableLocalCache())
	if err != nil {
		log.Fatal(err)
	}
	data, err := client.GetTarget("trusted_root.json")
	if err != nil {
		log.Fatal(err)
	}
	if _, err := root.NewTrustedRootFromJSON(data); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("trusted_root.json", data, 0644); err != nil {
		log.Fatal(err)
	}
}
