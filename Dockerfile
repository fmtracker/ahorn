FROM elixir:1.18.6-otp-28-alpine AS build
WORKDIR /src
ENV MIX_ENV=prod LANG=C.UTF-8
RUN mix local.hex --force && mix local.rebar --force
COPY mix.exs mix.lock ./
COPY config config
RUN mix deps.get --only prod && mix deps.compile
COPY priv priv
COPY lib lib
COPY rel rel
RUN mix release

# The same image, so the C libraries are those the release was built against.
FROM elixir:1.18.6-otp-28-alpine
ENV LANG=C.UTF-8
COPY --from=build /src/_build/prod/rel/ahorn /ahorn
USER 65534:65534
# All state is in PostgreSQL: set AHORN_DATABASE_URL. The sign-in pages listen here when
# AHORN_WEB_LISTEN=:5883.
EXPOSE 5883
CMD ["/ahorn/bin/ahorn", "start"]
