package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/internal/remote"
	"github.com/pablo-botella/mskblob/msks3"
)

// The names of the shared package, as this command has always called them.
const (
	remoteScheme   = remote.Scheme
	envCredentials = remote.EnvCredentials
)

type remoteProfile = remote.Profile

// remoteHelp closes the help of every command that reads blobs.
const remoteHelp = "A blob may also be s3://id/key, in any S3-compatible store. The id is a profile of the\n" +
	"JSON file given by -credentials (or " + envCredentials + "), which names the store and the bucket:\n" +
	`  {"<id>":{"endpoint":"https://..","region":"..","bucket":"..","path_style":true,` + "\n" +
	`          "access_key":"..","secret_key":".."}}` + "\n" +
	"\"bucket\" may be left out when it is called like the id. Each key may also be given as _b64, in\n" +
	"base64; as _env, the name of an environment variable holding it; or as _env_b64."

// remoteAccess is what a command was told about reaching a store: where the
// credentials file is. Never the keys themselves — a command line is seen by others
// and remembered by the shell.
type remoteAccess struct {
	credentials string      // empty = the file MSKBLOB_CREDENTIALS names
	parallel    int         // parts of an upload sent at once; 0 = defaultParallel
	resume      *resumeFile // where unfinished uploads are kept to go on with; nil = nowhere
}

// uploadPartSize is the size of the parts a blob is sent in; 0 leaves it to msks3.
// Only tests give it a value, to have parts without megabytes.
var uploadPartSize int64

// The parts of an upload that go at once: what is taken when nothing is said, and
// the most that can be asked for.
const (
	defaultParallel = 16
	maxParallel     = 32
)

// parallelFlag declares -parallel on a command that uploads.
func parallelFlag(fs *flag.FlagSet, a *remoteAccess) {
	fs.IntVar(&a.parallel, "parallel", 0, fmt.Sprintf("for an s3:// output: parts sent at once, 1 to %d (default %d)", maxParallel, defaultParallel))
}

// sending is how many parts go at once, as asked.
func (a remoteAccess) sending() (int, error) {
	switch {
	case a.parallel == 0:
		return defaultParallel, nil
	case a.parallel < 1 || a.parallel > maxParallel:
		return 0, fmt.Errorf("-parallel is %d: it goes from 1 to %d", a.parallel, maxParallel)
	}
	return a.parallel, nil
}

// remoteFlags declares -credentials on a command that takes s3:// blobs.
func remoteFlags(fs *flag.FlagSet) *remoteAccess {
	a := &remoteAccess{}
	fs.StringVar(&a.credentials, "credentials", "", "for an s3://id/key blob: the JSON credentials file with the profile <id> (default: the one "+envCredentials+" names)")
	return a
}

func isRemote(name string) bool { return remote.IsRemote(name) }

func openObject(name string, a remoteAccess) (*msks3.Object, error) {
	return remote.OpenObject(name, a.credentials)
}

func locate(name string, a remoteAccess) (msks3.Config, string, string, error) {
	return remote.Locate(name, a.credentials)
}

func loadProfile(a remoteAccess, id string) (remoteProfile, error) {
	return remote.LoadProfile(a.credentials, id)
}

// localOnly rejects an s3:// name given to a flag that cannot take one, instead of
// letting it fail as a file that does not exist.
func localOnly(cmd, flagName, name string) error {
	if isRemote(name) {
		return fmt.Errorf("%s: %s takes a local file, not %q: s3:// blobs can be read by info, list, dump and serve, and written by create and upload", cmd, flagName, name)
	}
	return nil
}

// openBlob opens a blob by name: a file on disk, or s3://id/key.
func openBlob(name string, a remoteAccess) (*mskblob.Blob, error) {
	if !isRemote(name) {
		return mskblob.Open(name)
	}
	obj, err := openObject(name, a)
	if err != nil {
		return nil, err
	}
	return mskblob.OpenReaderAt(obj, obj.Size())
}

// readHeader is mskblob.ReadHeader for a blob named as in openBlob.
func readHeader(name string, a remoteAccess) (mskblob.Header, error) {
	if !isRemote(name) {
		return mskblob.ReadHeader(name)
	}
	b, err := openBlob(name, a)
	if err != nil {
		return mskblob.Header{}, err
	}
	defer b.Close()
	return b.Header(), nil
}

// openServedBlob is openBlob for a server, where a read that fails has nobody to
// return the error to: the response is just cut short. It says so on stderr.
func openServedBlob(name string, a remoteAccess) (*mskblob.Blob, error) {
	if !isRemote(name) {
		return openBlob(name, a)
	}
	obj, err := openObject(name, a)
	if err != nil {
		return nil, err
	}
	return mskblob.OpenReaderAt(reportingReader{obj, name}, obj.Size())
}

type reportingReader struct {
	r    io.ReaderAt
	name string
}

func (r reportingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.r.ReadAt(p, off)
	if err != nil && err != io.EOF {
		hint := ""
		if errors.Is(err, msks3.ErrChanged) {
			hint = " (restart the server to serve the new one)"
		}
		fmt.Fprintf(os.Stderr, "serve: reading %s: %v%s\n", r.name, err, hint)
	}
	return n, err
}

// remoteID returns the id of the blob an s3:// name holds, "" when there is nothing
// there or it is not a blob. Not being able to tell is an error.
func remoteID(name string, a remoteAccess) (string, error) {
	obj, err := openObject(name, a)
	if err != nil {
		var e *msks3.Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			return "", nil
		}
		return "", err
	}
	b, err := mskblob.OpenReaderAt(obj, obj.Size())
	if err != nil {
		return "", nil
	}
	defer b.Close()
	return b.Header().ID, nil
}

// upload stores a local file under an s3:// name, showing how it goes when somebody is
// looking. Interrupting it discards what was sent.
func upload(file, name string, a remoteAccess) error {
	cfg, bucket, key, err := locate(name, a)
	if err != nil {
		return err
	}
	if cfg.Parallel, err = a.sending(); err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if st, err := os.Stderr.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		started := time.Now()
		cfg.Progress = func(stored, size int64) {
			fmt.Fprint(os.Stderr, "\r"+progressText(stored, size, time.Since(started)))
			if stored == size {
				fmt.Fprintln(os.Stderr)
			}
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	_, err = msks3.Put(ctx, cfg, bucket, key, f, fi.Size())
	return err
}

// cmdUpload implements `upload`: a blob that already exists as a file goes to a
// store as it is, without being rebuilt.
func cmdUpload(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob upload -blob <file.blob> -out <s3://id/key> [-parallel n] [-credentials file]\n\n" +
			"Stores a blob file in an S3-compatible store, as it is, replacing the object of that name.\n" +
			"What is over 16 MiB goes in parts, 16 at once (-parallel), each retried on its own; the\n" +
			"store shows the object whole or not at all. Ctrl+C cancels and discards what was sent. A\n" +
			"file that is not a blob is refused.\n\n" + remoteHelp)
		return nil
	}
	fs := flag.NewFlagSet("upload", flag.ContinueOnError)
	blob := fs.String("blob", "", "the .blob file to upload")
	out := fs.String("out", "", "where to store it: s3://id/key")
	remote := remoteFlags(fs)
	parallelFlag(fs, remote)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *blob == "" {
		return missingFlag("upload", "-blob <file.blob>")
	}
	if *out == "" {
		return missingFlag("upload", "-out <s3://id/key>")
	}
	if err := localOnly("upload", "-blob", *blob); err != nil {
		return err
	}
	if !isRemote(*out) {
		return fmt.Errorf("upload: -out must be s3://id/key, not %q", *out)
	}
	h, err := mskblob.ReadHeader(*blob)
	if err != nil {
		return fmt.Errorf("upload: cannot read blob %q: %w", *blob, err)
	}
	if err := upload(*blob, *out, *remote); err != nil {
		return fmt.Errorf("upload: %q to %q: %w", *blob, *out, err)
	}
	fmt.Printf("uploaded %s to %s (%d items, id %s) in %s\n", *blob, *out, h.Count, h.ID, took(started))
	return nil
}

// progressText is the line that tells how an upload goes: what is stored, of how
// much, and — once there is something to measure — at what pace and how long the
// rest will take at it. The pace is the mean since the start, so it settles as the
// upload goes on. The line is padded to cover a longer one written before it.
func progressText(stored, size int64, elapsed time.Duration) string {
	const mib = 1 << 20
	s := fmt.Sprintf("uploaded %d of %d MiB (%d%%)", stored/mib, size/mib, min(100, stored*100/max(size, 1)))
	if pace := mibPerSecond(stored, elapsed); pace > 0 && stored > 0 {
		s += fmt.Sprintf(", %.2f MiB/s", pace)
		if left := size - stored; left > 0 {
			eta := time.Duration(float64(left) / mib / pace * float64(time.Second))
			s += ", " + eta.Round(time.Second).String() + " left"
		}
	}
	return fmt.Sprintf("%-72s", s)
}

// strictError is what the check given to storeBlob objected: the blob was made, and
// thrown away for it.
type strictError struct{ error }

// storeBlob packs items into a blob under an s3:// name as it reads them, with no
// file in between. check, if there is one, sees the header of what was made before
// the store is told to keep it: an error there, or anywhere else, leaves the store
// with what it had. Interrupting it does the same. parts is in how many pieces it went.
func storeBlob(ctx context.Context, name string, a remoteAccess, items []mskblob.Item, opts mskblob.Options, check func(mskblob.Header) error) (h mskblob.Header, parts int, err error) {
	cfg, bucket, key, err := locate(name, a)
	if err != nil {
		return h, 0, err
	}
	if cfg.Parallel, err = a.sending(); err != nil {
		return h, 0, err
	}
	// What it will weigh, as far as the files on disk tell: it sets the size of the
	// parts and is what the progress is measured against.
	head := mskblob.HeadSize(items)
	expect := head
	for _, in := range items {
		if in.Content != nil {
			continue
		}
		if fi, err := os.Stat(in.Src); err == nil {
			expect += fi.Size()
		}
	}
	watched := false
	if st, err := os.Stderr.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		watched = true
		started := time.Now()
		cfg.Progress = func(stored, size int64) {
			fmt.Fprint(os.Stderr, "\r"+progressText(stored, size, time.Since(started)))
		}
	}
	cfg.PartSize = uploadPartSize
	if a.resume != nil {
		cfg.Resume = &msks3.Resume{
			UploadID: a.resume.id(name),
			Began: func(id string) error {
				if err := a.resume.began(name, id); err != nil {
					return fmt.Errorf("the upload cannot be kept to go on with it: %w", err)
				}
				return nil
			},
		}
	}
	w, err := msks3.Create(ctx, cfg, bucket, key, head, expect)
	if err != nil {
		return h, 0, err
	}
	defer w.Abort()
	h, err = mskblob.WriteTo(w, items, opts)
	if err == nil && check != nil {
		if e := check(h); e != nil {
			err = strictError{e}
		}
	}
	if err == nil {
		err = w.Close()
	}
	if watched {
		fmt.Fprintln(os.Stderr)
	}
	if n := w.Resumed(); n > 0 {
		fmt.Printf("%s: went on with an upload that was cut: %d of its parts were already in the store\n", name, n)
	}
	return h, w.Parts(), err
}
