#!/bin/sh
# The health check of the image. It asks the server for /ping on the listener that serves the API, found
# the way the server finds it: from the environment, then from the command line of the running server,
# whose options take precedence over the environment.

port=${REMARK_PORT:-8080}
address=${REMARK_ADDRESS:-}
url=${REMARK_URL:-}
ssl_type=${SSL_TYPE:-none}
ssl_port=${SSL_PORT:-8443}
acme_location=${SSL_ACME_LOCATION:-./var/acme}

set_option() {
	case $1 in
	--port) port=$2 ;;
	--address) address=$2 ;;
	--url) url=$2 ;;
	--ssl.type) ssl_type=$2 ;;
	--ssl.port) ssl_port=$2 ;;
	--ssl.acme-location) acme_location=$2 ;;
	esac
}

# an option is given as --name=value or as --name value
pid=$(pgrep -o '^remark42$')
if [ -n "$pid" ]; then
	name=
	while IFS= read -r arg; do
		if [ -n "$name" ]; then
			set_option "$name" "$arg"
			name=
			continue
		fi
		case $arg in
		--port=* | --address=* | --url=* | --ssl.type=* | --ssl.port=* | --ssl.acme-location=*)
			set_option "${arg%%=*}" "${arg#*=}"
			;;
		--port | --address | --url | --ssl.type | --ssl.port | --ssl.acme-location) name=$arg ;;
		esac
	done <<EOF
$(tr '\0' '\n' <"/proc/$pid/cmdline")
EOF
fi

# the server listens on every address when none is set; an IPv6 address is given in brackets
case $address in
"" | "*" | 0.0.0.0 | "[::]") target=localhost ;;
*) target=$address ;;
esac

# every request goes straight to the server: a proxy set for the server's outbound requests in the
# environment of the container would otherwise carry them
probe() {
	curl --noproxy '*' --silent --output /dev/null "$@"
}

# without SSL the http port serves the API; with SSL it redirects to https or answers the ACME
# challenge, and the https port serves the API
probe --fail --show-error "http://$target:$port/ping" || exit 1

case $ssl_type in
static)
	# the certificate is for the host of the remark URL, not for the address asked
	probe --fail --show-error --insecure "https://$target:$ssl_port/ping" || exit 1
	;;
auto)
	# autocert answers only the host of the remark URL, and asks Let's Encrypt for a certificate it
	# does not have yet. Once the certificate is in its cache the check asks for /ping under that host.
	# Before that it asks under localhost, which autocert refuses in the TLS handshake, as a name of
	# one label, without contacting Let's Encrypt, so the refusal shows the https listener is up
	host=${url#*://}
	host=${host%%/*}
	host=${host##*@}
	host=$(echo "${host%:*}" | tr '[:upper:]' '[:lower:]')
	if [ -f "$acme_location/$host" ]; then
		probe --fail --show-error --insecure --connect-to "::$target:$ssl_port" "https://$host/ping" || exit 1
	else
		probe --insecure --connect-to "::$target:$ssl_port" "https://localhost/ping"
		case $? in
		0 | 35) ;;
		*) exit 1 ;;
		esac
	fi
	;;
esac
exit 0
