'use strict;'; /* eslint-env node */
/* eslint-disable @typescript-eslint/no-var-requires -- CommonJS webpack config */

const MonacoWebpackPlugin = require('monaco-editor-webpack-plugin');
const CopyWebpackPlugin = require('copy-webpack-plugin');
const HtmlWebpackPlugin = require('html-webpack-plugin');
const MiniCssExtractPlugin = require('mini-css-extract-plugin');
const {EsbuildPlugin} = require('esbuild-loader');
// const BundleAnalyzerPlugin = require('webpack-bundle-analyzer').BundleAnalyzerPlugin;
const webpack = require('webpack');

const isProd = process.env.NODE_ENV === 'production';
const base = process.env.ARGO_BASE_HREF || '/';
let proxyTarget = '';
if (!isProd) {
    const isSecure = process.env.ARGO_SECURE === 'true';
    proxyTarget = `${isSecure ? 'https' : 'http'}://localhost:2746`;
}

console.log(`Bundling for ${isProd ? 'production' : 'development'}...`);

const cssLoader = isProd ? MiniCssExtractPlugin.loader : 'style-loader';

const config = {
    mode: isProd ? 'production' : 'development',
    entry: {
        main: './src/index.tsx'
    },
    output: {
        filename: '[name].[contenthash].js',
        path: __dirname + '/dist/app'
    },

    // Omit source maps from embedded production binaries by default (opt in
    // via ARGO_UI_SOURCEMAPS=true) so multi-MB .js.map files are not compiled
    // into argo-server via ui/embed.go.
    devtool: isProd ? (process.env.ARGO_UI_SOURCEMAPS === 'true' ? 'source-map' : false) : 'eval-source-map',

    optimization: {
        // EsbuildPlugin minifies JS and CSS (never touching HTML, preserving
        // `<base href="...">` quotes for the server rewrite) and runs an order
        // of magnitude faster than Terser.
        minimizer: isProd ? [new EsbuildPlugin({target: 'es2022', css: true})] : undefined,
        splitChunks: isProd
            ? {
                  chunks: 'async',
                  maxInitialRequests: 6,
                  maxAsyncRequests: 10,
                  cacheGroups: {
                      reactVendor: {
                          test: /[\\/]node_modules[\\/](react|react-dom|react-router|react-router-dom|history)[\\/]/,
                          name: 'vendor-react',
                          chunks: 'initial',
                          priority: 20
                      },
                      rxjsVendor: {
                          test: /[\\/]node_modules[\\/]rxjs[\\/]/,
                          name: 'vendor-rxjs',
                          chunks: 'initial',
                          priority: 15
                      },
                      defaultVendors: {
                          test: /[\\/]node_modules[\\/]/,
                          priority: -10,
                          reuseExistingChunk: true
                      }
                  }
              }
            : false
    },

    resolve: {
        extensions: ['.ts', '.tsx', '.js', '.json', '.ttf'],
        fallback: {fs: false} // ignore `node:fs` on front-end
    },

    module: {
        rules: [
            {
                test: /\.tsx?$/,
                loader: 'esbuild-loader'
            },
            {
                enforce: 'pre',
                exclude: [/node_modules\/monaco-editor/],
                test: /\.js$/,
                use: ['esbuild-loader']
            },
            // Production extracts CSS into files the browser downloads in parallel
            // with the scripts; injecting it from JavaScript at runtime delayed
            // styling and needed `style-src 'unsafe-inline'`. `url: false` leaves
            // url() references as written: they resolve against <base href>,
            // which is where CopyWebpackPlugin puts the assets.
            {
                test: /\.scss$/,
                use: [cssLoader, {loader: 'css-loader', options: {url: false, import: false}}, 'sass-loader']
            },
            {
                test: /\.css$/,
                use: [cssLoader, {loader: 'css-loader', options: {url: false, import: false}}]
            },
            {
                test: /\.(png|svg|jpg|jpeg|gif)$/i,
                type: 'asset/resource'
            },
            {
                test: /\.(woff|woff2|eot|ttf|otf)$/i,
                type: 'asset/resource'
            }
        ]
    },
    plugins: [
        new webpack.DefinePlugin({
            'process.env.DEFAULT_TZ': JSON.stringify('UTC'),
            'process.env.NODE_ENV': JSON.stringify(process.env.NODE_ENV || 'development'),
            'SYSTEM_INFO': JSON.stringify({
                version: process.env.VERSION || 'latest'
            })
        }),
        new HtmlWebpackPlugin({
            template: 'src/index.html',
            // src/index.html writes <base href="..."> itself, ahead of the assets
            // it loads, to support a non-root base ("--base-href" or "ARGO_BASE_HREF").
            baseHref: base,
            // Quote-preserving, slash-dropping minification: the server rewrites
            // the exact `<base href="...">` form for a non-root base href.
            minify: isProd && {
                collapseWhitespace: true,
                removeComments: true,
                removeRedundantAttributes: true,
                removeScriptTypeAttributes: true,
                removeStyleLinkTypeAttributes: true,
                useShortDoctype: true
            }
        }),
        ...(isProd ? [new MiniCssExtractPlugin({filename: '[name].[contenthash].css', chunkFilename: '[name].[contenthash].css'})] : []),
        new CopyWebpackPlugin({
            patterns: [
                {
                    from: 'src/assets',
                    to: 'assets'
                },
                {
                    from: 'node_modules/argo-ui/src/assets',
                    to: 'assets'
                },
                {
                    // Only the woff2 faces the stylesheets load: every supported browser
                    // takes the woff2 source first, so the TTFs were dead weight in the
                    // server binary, and the v4 compatibility face is never referenced.
                    from: 'node_modules/@fortawesome/fontawesome-free/webfonts/fa-{solid-900,regular-400,brands-400}.woff2',
                    to: 'assets/fonts/[name][ext]'
                },
                {
                    from: '../api/openapi-spec/swagger.json',
                    to: 'assets/openapi-spec/swagger.json'
                },
                {
                    from: '../api/jsonschema/schema.json',
                    to: 'assets/jsonschema/schema.json'
                },
                {
                    from: 'node_modules/monaco-editor/min/vs/base/browser/ui/codicons/codicon/',
                    to: '.'
                }
            ]
        }),
        new webpack.IgnorePlugin({resourceRegExp: /^\.\/locale$/, contextRegExp: /moment$/}),
        new MonacoWebpackPlugin({languages: ['json', 'yaml']})
        // new BundleAnalyzerPlugin()
    ],

    devServer: {
        server: process.env.ARGO_UI_SECURE === 'true' ? 'https' : 'http',
        // this needs to be disabled to allow EventSource to work
        compress: false,
        // Show compile and runtime errors in the overlay, but leave warnings (such as Sass deprecations) in the terminal:
        // the overlay covers the whole page and blocks every click.
        client: {
            overlay: {errors: true, warnings: false, runtimeErrors: true}
        },
        // Docs: https://github.com/bripkens/connect-history-api-fallback
        historyApiFallback: {
            disableDotRule: true,
            // Needed to fix 404s: https://github.com/webpack/webpack-dev-server/issues/1457#issuecomment-415527819
            index: base
        },
        devMiddleware: {
            publicPath: base
        },
        headers: {
            'X-Frame-Options': 'SAMEORIGIN'
        },
        proxy: [
            {
                // Proxy paths handled by the API server defined at https://github.com/argoproj/argo-workflows/blob/cb7ebd9393f3322abf455d906e39a3a976421b30/server/apiserver/argoserver.go#L413-L428
                context: ['api/v1', 'artifact-files', 'artifacts', 'input-artifacts', 'artifacts-by-uid', 'input-artifacts-by-uid', 'upload-artifacts', 'oauth2', 'auth'].map(
                    path => `${base}${path}`
                ),
                target: proxyTarget,
                secure: false,
                // Rewrite the base href for non-root paths
                // Docs: https://github.com/chimurai/http-proxy-middleware?tab=readme-ov-file#pathrewrite-objectfunction
                pathRewrite: {[`^${base}`]: ''},
                xfwd: true // add x-forwarded-* headers to simulate real-world reverse proxy servers
            }
        ]
    }
};

module.exports = config;
