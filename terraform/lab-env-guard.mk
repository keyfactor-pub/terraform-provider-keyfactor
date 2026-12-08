## terraform/lab-env-guard.mk
##
## There is NO default lab. Every target that talks to a lab reads its credentials, and its identity
## (Command host, Kubernetes cluster, kfclab spec), from the env file named by KEYFACTOR_ENV_FILE, and
## that file must be named explicitly:
##
##   make <target> KEYFACTOR_ENV_FILE=~/.env_kfclab_kind
##
## KEYFACTOR_ENV_FILE used to default to one particular file in the home directory, so a run that forgot to name its lab went to
## whichever lab that file pointed at. Now, when it is not set (or empty), referencing it is a make
## error, raised only by a target that actually needs a lab (the variable is recursive, so the error
## fires when a recipe expands it, not when the makefile is parsed: `make testunit` and friends are
## unaffected). harness/lab-preflight.sh then checks that the file declares one consistent lab.
##
## Included by demo-common.mk (the demos), terraform/GNUmakefile and the root GNUmakefile.
ifeq ($(strip $(KEYFACTOR_ENV_FILE)),)
override KEYFACTOR_ENV_FILE = $(error KEYFACTOR_ENV_FILE is not set. There is deliberately no default lab: name the env file of the lab you mean to run against, for example KEYFACTOR_ENV_FILE=~/.env_kfclab_kind (see terraform/lab-env.example for the keys it must declare))
endif
