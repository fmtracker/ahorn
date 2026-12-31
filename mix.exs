defmodule Ahorn.MixProject do
  use Mix.Project

  def project do
    [
      app: :ahorn,
      version: "1.0.0",
      elixir: "~> 1.18",
      elixirc_paths: if(Mix.env() == :test, do: ["lib", "test/support"], else: ["lib"]),
      start_permanent: Mix.env() == :prod,
      deps: deps(),
      releases: [ahorn: [include_executables_for: [:unix], strip_beams: true]]
    ]
  end

  def application, do: [extra_applications: [:logger, :crypto, :ssl], mod: {Ahorn.Application, []}]

  defp deps do
    [
      {:bandit, "~> 1.11"},
      {:finch, "~> 0.20"},
      {:mint_web_socket, "~> 1.0"},
      {:plug, "~> 1.18"},
      {:postgrex, "~> 0.21"},
      # libvips, for the colour of a cover only.
      {:vix, "~> 0.35"}
    ]
  end
end
