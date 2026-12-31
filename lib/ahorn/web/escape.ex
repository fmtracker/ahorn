defmodule Ahorn.Web.Escape do
  @moduledoc "An EEx engine that escapes everything `<%= %>` puts out, so no page can forget to."
  @behaviour EEx.Engine

  defdelegate init(opts), to: EEx.Engine
  defdelegate handle_body(state), to: EEx.Engine
  defdelegate handle_text(state, meta, text), to: EEx.Engine
  defdelegate handle_begin(state), to: EEx.Engine

  # The output of a block, already escaped inside.
  def handle_end(state), do: {:safe, EEx.Engine.handle_end(state)}

  def handle_expr(state, "=", expr) do
    EEx.Engine.handle_expr(state, "=", quote(do: unquote(__MODULE__).escape(unquote(expr))))
  end

  def handle_expr(state, marker, expr), do: EEx.Engine.handle_expr(state, marker, expr)

  # Blocks give {:safe, text}, a comprehension a list of them, and a missed `if` nil.
  def escape({:safe, text}), do: text
  def escape(nil), do: ""
  def escape(list) when is_list(list), do: Enum.map_join(list, &escape/1)
  def escape(value), do: value |> to_string() |> Plug.HTML.html_escape()
end
