// Command demo runs the doctor's web page on demo data, with no real media
// server: a fake Jellyfin that serves an invented library, and a seeded
// database so that every screen has something to show. It is for
// screenshots, design reviews and trying the page out; see README.md.
//
//	go run ./scripts/demo -seed DIR [-listen ADDR]  write DIR/dpd.db with demo rows (its connectors on ADDR), then exit
//	go run ./scripts/demo -stubs DIR                 write the stand-in media tools run.sh uses into DIR, then exit
//	go run ./scripts/demo -views URL -listen ADDR   serve views of the playdocarr at URL: each set-up step and Home state
//	go run ./scripts/demo [-listen ADDR]            serve the fake Jellyfin, Radarr, Sonarr and qBittorrent (default 127.0.0.1:8096)
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	seedDir := flag.String("seed", "", "write DIR/dpd.db with demo rows and exit")
	listen := flag.String("listen", fakeAddr, "address of the fake Jellyfin and connectors")
	stubDir := flag.String("stubs", "", "write the stand-in media tools into DIR and exit")
	viewsOf := flag.String("views", "", "serve the new-user journey as views of the playdocarr at this URL")
	flag.Parse()
	if *viewsOf != "" {
		log.Printf("journey views on http://%s/demo/", *listen)
		s := &http.Server{Addr: *listen, Handler: journeyHandler(*viewsOf, time.Now()), ReadHeaderTimeout: 10 * time.Second}
		log.Fatal(s.ListenAndServe())
	}
	if *stubDir != "" {
		if err := writeStubs(*stubDir); err != nil {
			fmt.Fprintln(os.Stderr, "demo: stubs:", err)
			os.Exit(1)
		}
		return
	}
	fakeAddr = *listen // the seeded connectors point at the fake
	if *seedDir != "" {
		if err := seed(*seedDir); err != nil {
			fmt.Fprintln(os.Stderr, "demo: seed:", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "demo: seeded %s/dpd.db\n", *seedDir)
		return
	}
	logf := func(f string, a ...any) { log.Printf(f, a...) }
	logf("fake jellyfin: %d items on http://%s", len(library), *listen)
	s := &http.Server{Addr: *listen, Handler: fakeHandler(logf), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(s.ListenAndServe())
}
