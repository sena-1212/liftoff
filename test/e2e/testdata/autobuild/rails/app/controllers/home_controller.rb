class HomeController < ApplicationController
  def index
    render plain: "hello from rails"
  end
end
