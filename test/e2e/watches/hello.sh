#!/bin/sh
# pw-watch: hello
# every: 5m
# timeout: 20s
# respond: "Nothing to find: a watch that needs no connection."
echo "{\"key\": \"hello\", \"summary\": \"hello from $(id -un) on $(uname -s)\"}"
