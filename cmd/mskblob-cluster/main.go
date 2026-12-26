// Command mskblob-cluster serves and queries a cluster of blobs as one tree of files.
//
// A cluster is a JSON file of routes, each one read from a blob that is on disk or in
// an S3-compatible store. It is the only thing the command is given.
package main

// The docs of this module — its README, AGENTS.md and skill — are made out of
// _mkskill/, and so is its version: the first line makes them again, the second
// writes what the version is written in (__publish.bat) without changing it.
//go:generate go run github.com/pablo-botella/mkskill/cmd/mkskill -q build
//go:generate go run github.com/pablo-botella/mkskill/cmd/mkskill -q -vbuild

import (
	"fmt"
	"os"
	"runtime/debug"
	"strings"
)

const usageText = `mskblob-cluster serves and queries a cluster of blobs as one tree of files.

usage: mskblob-cluster <command> <cluster.json> [arguments]

  serve   <cluster.json>                    serve the files of the cluster over HTTP
  info    <cluster.json>                    the routes, their blobs and their totals
  list    <cluster.json> [route]            the files of a route, or of all of them
  find    <cluster.json> <pattern>          files by name in every route; * and ? stand for anything
  get     <cluster.json> <path> [outfile]   one file, by its path in the cluster
  index   <cluster.json> [-force]           read again the blobs that are new or were replaced
  report  <cluster.json> -out <name> [-sha256] [-source] [-parallel n]
                                          what the cluster holds, file by file, as CSV files
  token   <name>                          make a token for "tokens", and its entry
  version

The cluster file says everything, and paths in it are relative to where it is:

  {"credentials": "credentials.json",
   "db":          "cluster.db",
   "addr":        "127.0.0.1:8080",
   "tls":         {"cert": "cert.pem", "key": "key.pem"},
   "recurse":     false,
   "tokens":      [{"name": "app", "token_sha256": "..", "routes": ["/data/2401"]}],
   "routes": {
     "/data/2401": {"location": "s3://web/data_2401.blob"},
     "/data/2402": {"location": ["data_2402.blob", "s3://web/data_2402.blob"],
                    "source_original": "c:/data/2402"}}}

Only "routes", or "hosts", is needed. A route
 is the beginning of a path: /data/2401/a/b.pdf is the
entry a/b.pdf of the blob of /data/2401. "location" is always a blob, a file or
s3://id/key, where id is a profile of the credentials file, as in mskblob; a list of
them are copies of the same blob, and the next is read when one fails.

"db" is the index of the cluster, a SQLite file made out of the blobs: with it a file is
found, and read at its place in its blob, without reading the index of the blob again.
It is made when missing (default: the cluster file, ended in .db) and can be deleted.

"source_original" is the folder a blob was made from, when it was made straight out of
one. It is not a blob and nothing is served from it: it is only what report -source
compares the blob with. "recurse" says those folders are read with what is under them.

"tokens" makes serve answer only requests that carry one of them, as "Authorization:
Bearer <token>": 401 without one, 403 for a route the token does not reach. A token
reaches every route unless its "routes" name some. The file holds the SHA-256 of each
token, never the token: mskblob-cluster token <name> makes one and writes both. Or they are in a table of
keys and values of a database: {"sqlite": "app.db", "table": "t", "k": "k", "v": "v"}, or
"mysql": {"addr", "db", "user", "password_env"} in place of "sqlite"; the key is the token
and the value JSON, {"name": "..", "routes": [".."]}. Left out, serve answers whoever asks.
Over plain HTTP a token is sent in the clear: use "tls" when what asks is not on this
machine.

"urls" adds addresses made up by an application, /base/<k>, each one a row of a table
of a MySQL database that says the file it stands for, the cookie it is for, until when
and how many times: {"base": "/d/", "mysql": {..}, "table": "t"}, with the columns id, k,
v, active, cookie, tsexpire, maxserve, served and log, or as "columns" names them. serve
writes only served and log. They need no token, and anything wrong with one is a 404.
Nothing is ever listed.

"hosts" makes serve answer each domain with its own: {"www.example.com": {"static": {..},
"router": {..}, "urls": {..}, "cert": "..", "key": ".."}}, and "*" for every other domain.
"static" is paths read from a blob, each like a route, where "/" is all of the domain;
"default_document": ["index.html"] is what a folder is answered with, and
"remove_extensions": [".html"] lets /about find about.html. "router" is paths handed to
another server, "/api": "http://127.0.0.1:3000/internal", with whatever they are asked
with; tokens are not asked for there. "urls" is {"base": "/files/"}, in the database of
the "urls" of the cluster. "cert" and "key" are the certificate of the domain, PEM, read
again when the files change. The blob of a static path is the route //domain/path.

"certs": "folder" is a folder of .pfx files with the certificates, whatever domains they
are for: the one for a domain is the one that says so. It is read again when it changes.
A certs.json in it says how they are opened: {"password_env": "NAME"}.


"routes" and "hosts" may each be a table of keys and values instead: {"sqlite": "app.db",
"table": "t", "k": "k", "v": "v"}, or "mysql"; the key is the route or the domain and the
value the JSON that would be written here for it.

"reload": "/-/reload" is an address that makes serve read the cluster again, file and
tables, without stopping. It is answered only to this machine.

report writes <name>_summary.csv and <name>_blobs.csv (route;name;size;crc32;sha256).
On its own it lists the indexes of the blobs, reading no data. -sha256 reads every blob
whole: the SHA-256 of each file, and its CRC-32 worked out again and checked. -source
reads the folders too, writes <name>_sources.csv and compares: <name>_diff.csv has a
row for each file missing on a side or not the same on both. It ends in error when
anything is wrong.
`

// buildVersion is the version of the module this was built from, as Go stamps it:
// the tag, when installed with one. A build made in a clone has none and says "dev".
func buildVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok || bi.Main.Version == "" || bi.Main.Version == "(devel)" {
		return "dev"
	}
	return bi.Main.Version
}

func main() {
	// The commands that write the docs this carries are mkskill's: it runs one
	// when that is what was asked for.
	if err, done := MkskillSpec.CheckParams(); done {
		return
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if len(os.Args) == 2 && os.Args[1] == "version" {
		// What release this says it is, and what was built.
		fmt.Println("mskblob-cluster " + MkskillSpec.Version + " (" + buildVersion() + ")")
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "token" {
		if err := cmdToken(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) < 3 {
		fmt.Print(usageText)
		fmt.Printf("\nThe docs this carries, written out:\n\n  %s\n", strings.ReplaceAll(MkskillSpec.Usage(false), "\n", "\n  "))
		if len(os.Args) > 1 {
			os.Exit(2)
		}
		return
	}
	commands := map[string]func(*cluster, *store, []string) error{
		"serve":  cmdServe,
		"info":   cmdInfo,
		"list":   cmdList,
		"find":   cmdFind,
		"get":    cmdGet,
		"index":  cmdIndex,
		"report": cmdReport,
	}
	run, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "error: mskblob-cluster has no command %q\n\n%s", os.Args[1], usageText)
		fmt.Fprintf(os.Stderr, "\nThe docs this carries, written out:\n\n  %s\n", strings.ReplaceAll(MkskillSpec.Usage(false), "\n", "\n  "))
		os.Exit(2)
	}
	if err := work(run, os.Args[2], os.Args[3:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// work runs a command on a cluster: every one of them begins by reading the cluster file
// and opening its index.
func work(run func(*cluster, *store, []string) error, file string, args []string) error {
	g, err := loadCluster(file)
	if err != nil {
		return err
	}
	st, err := openStore(g.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	return run(g, st, args)
}
