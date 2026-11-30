#!/bin/sh
# pw-watch: hello
# every: 5m
# timeout: 20s
# respond: "Nothing to find: the M2 exit test's watch that needs no connection."
echo "{\"key\": \"m2/hello\", \"summary\": \"hello from $(id -un) on $(uname -s)\"}"
