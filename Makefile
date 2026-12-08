# AWS settings are explicit so a shell AWS_PROFILE/AWS_REGION can't redirect a
# deploy. Override with e.g. `make deploy PROFILE=myprofile`.
PROFILE ?= default
REGION  ?= us-east-2
AWS     := aws --profile $(PROFILE) --region $(REGION)

# Local Mongo from docker-compose.yml. Integration tests read MONGO_TEST_URI
# (never MONGO_URI) so they can't touch the Atlas database by accident.
LOCAL_MONGO_URI ?= mongodb://localhost:27017

# Base URL for `make smoke`; point it at the deployed API with URL=...
URL ?= http://localhost:8080

BOOTSTRAP_STACK := food-tinder-bootstrap
APP_STACK       := food-tinder-app
CFN_DIR         := deploy/cloudformation
BUCKET_QUERY    := Stacks[0].Outputs[?OutputKey=='ArtifactsBucketName'].OutputValue
URL_QUERY       := Stacks[0].Outputs[?OutputKey=='ApiUrl'].OutputValue

.PHONY: test test-integration lint db-up db-down run smoke \
        build-lambda validate bootstrap deploy url destroy destroy-all

## test: run unit tests (integration tests skip without MONGO_TEST_URI)
test:
	go test ./...

## test-integration: run all tests, including those against local Mongo
test-integration: db-up
	MONGO_TEST_URI=$(LOCAL_MONGO_URI) go test -count=1 ./...

## db-up: start local MongoDB and wait until it is healthy
db-up:
	docker compose up -d --wait

## db-down: stop local MongoDB (data is kept in a volume)
db-down:
	docker compose down

## lint: check formatting and run go vet
lint:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go vet ./...

## run: start the API on :8080 against local MongoDB
# MONGO_URI is set explicitly so an exported Atlas URI is never used locally.
run: db-up
	MONGO_URI=$(LOCAL_MONGO_URI) go run ./cmd/api

## smoke: run the end-to-end smoke test against $(URL)
smoke:
	scripts/smoke.sh $(URL)

## build-lambda: cross-compile the Lambda binary for arm64 (build/lambda/bootstrap)
build-lambda:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags lambda.norpc -trimpath -ldflags="-s -w" \
		-o build/lambda/bootstrap ./cmd/lambda

## validate: check both CloudFormation templates with AWS
validate:
	$(AWS) cloudformation validate-template --template-body file://$(CFN_DIR)/bootstrap.yaml
	$(AWS) cloudformation validate-template --template-body file://$(CFN_DIR)/app.yaml

## bootstrap: one-time setup of the budget alert and artifacts bucket (needs ALERT_EMAIL)
bootstrap:
	@if [ -z "$(ALERT_EMAIL)" ]; then echo "ALERT_EMAIL is required, e.g. ALERT_EMAIL=you@example.com make bootstrap"; exit 1; fi
	$(AWS) cloudformation deploy --stack-name $(BOOTSTRAP_STACK) \
		--template-file $(CFN_DIR)/bootstrap.yaml \
		--parameter-overrides AlertEmail=$(ALERT_EMAIL) --no-fail-on-empty-changeset

## deploy: build, package and deploy the API stack (needs MONGO_URI)
# Quoted shell expansion keeps the URI's $, ? and &; @ stops make echoing it.
deploy: build-lambda
	@if [ -z "$$MONGO_URI" ]; then echo "MONGO_URI is required: export MONGO_URI='mongodb+srv://...'"; exit 1; fi
	@bucket="$$($(AWS) cloudformation describe-stacks --stack-name $(BOOTSTRAP_STACK) \
		--query "$(BUCKET_QUERY)" --output text)" && \
	$(AWS) cloudformation package --template-file $(CFN_DIR)/app.yaml \
		--s3-bucket "$$bucket" --output-template-file build/app.packaged.yaml
	@echo "deploying $(APP_STACK)..."
	@$(AWS) cloudformation deploy --template-file build/app.packaged.yaml --stack-name $(APP_STACK) \
		--capabilities CAPABILITY_IAM CAPABILITY_AUTO_EXPAND \
		--parameter-overrides "MongoUri=$$MONGO_URI" --no-fail-on-empty-changeset
	@echo "API URL: $$($(MAKE) -s url)"

## url: print the deployed API base URL (e.g. make smoke URL=$$(make -s url))
url:
	@$(AWS) cloudformation describe-stacks --stack-name $(APP_STACK) --query "$(URL_QUERY)" --output text

## destroy: delete the API stack (keeps the budget and bucket)
destroy:
	$(AWS) cloudformation delete-stack --stack-name $(APP_STACK)
	$(AWS) cloudformation wait stack-delete-complete --stack-name $(APP_STACK)

## destroy-all: delete everything, including the budget and artifacts bucket
destroy-all: destroy
	bucket="$$($(AWS) cloudformation describe-stacks --stack-name $(BOOTSTRAP_STACK) \
		--query "$(BUCKET_QUERY)" --output text)" && \
	$(AWS) s3 rm "s3://$$bucket" --recursive
	$(AWS) cloudformation delete-stack --stack-name $(BOOTSTRAP_STACK)
	$(AWS) cloudformation wait stack-delete-complete --stack-name $(BOOTSTRAP_STACK)
