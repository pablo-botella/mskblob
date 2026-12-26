//go:build !cgo

package main

// The index of a cluster is a SQLite database, and SQLite is C: this command is built
// with cgo, which takes a C compiler (gcc or clang) in the PATH. Built without it,
// it would compile and then fail to open any cluster, so it does not compile at all.
var _ = mskblob_cluster_is_built_with_cgo_and_a_C_compiler_see_its_README
