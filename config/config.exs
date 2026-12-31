import Config

config :logger, :default_handler, config: [type: :standard_error]
config :logger, :default_formatter, format: "$dateT$time $level $message\n", colors: [enabled: false]
# A crashed process's state may hold tokens.
config :logger, handle_sasl_reports: false

if config_env() == :test do
  config :ahorn, start: false
  config :logger, level: :critical
end
