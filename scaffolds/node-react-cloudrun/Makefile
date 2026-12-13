.PHONY: install test lint run build

install:
	npm ci --no-audit --no-fund

test: install
	npm test

# ESLint (JavaScript, React hooks and accessibility rules), a syntax check of
# the server, and a production build of the client. There is no type checker:
# this is plain JavaScript, so the tests are what catch a wrong value.
lint: install
	npm run check

build: install
	npm run build

# Two processes: the API on :8080 (signed in as LOCAL_DEV_USER) and Vite on :5173.
run: install
	npm run dev:api & npm run dev:web
