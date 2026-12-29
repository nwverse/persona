# Understand map request limits

If AMap stops returning places, check which limit the message names.

- **Requests too close together.** The extension tries once more. Wait before repeating the search.
- **Daily search allowance exhausted.** Place names and nearby searches share this allowance.
  Both pause until midnight in Beijing. Address lookup and route planning share a different allowance.

Check the [usage card](../../extensions/amap/README.md) before changing the connection.
The [request tests](../../extensions/amap/client_test.go) show which operations pause together.
