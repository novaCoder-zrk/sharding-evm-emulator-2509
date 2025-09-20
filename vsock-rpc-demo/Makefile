

DATETIME=$(shell date "+%Y%m%d%H%M%S")
GIT_BRANCH = $(shell git rev-parse --abbrev-ref HEAD)
GIT_COMMIT = $(shell git log --pretty=format:'%h' -n 1)

LOCALCONF_HOME=vsock-rpc/module/conf
GOLDFLAGS += -X "${LOCALCONF_HOME}.BuildTime=${DATETIME}"
GOLDFLAGS += -X "${LOCALCONF_HOME}.CurrentBranch=${GIT_BRANCH}"
GOLDFLAGS += -X "${LOCALCONF_HOME}.CurrentCommit=${GIT_COMMIT}"

build :
	cd main && go build -ldflags '${GOLDFLAGS}' -o ../vsock-rpc ./