# Distinguish missing pollen data from zero

A missing pollen reading for a city means the provider has no value for that
place or hour. A reported zero is an observation. Do not read a missing value as zero.

Check which city and hour you are viewing. The current air quality can be available
even when the forecast lacks pollen observations.

[How Weather reads the forecast](../../extensions/weather/air.go) · [Examples with unavailable readings](../../extensions/weather/air_outlook_test.go)
