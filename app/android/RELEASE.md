# Android release and Play internal testing

`.github/workflows/mobile-release.yml` builds a signed AAB of `dev.dodson.catenary` on every `v*` tag and uploads it to Play's **internal testing** track. `versionName` is the tag without the `v`; `versionCode` is the build's Unix time.

A release build reads `android/key.properties` (gitignored) and fails without it. Debug builds need nothing.

The steps below are the operator's, once. Run them from the repository root.

## 1 · Create the upload key

```sh
. ~/dev-tools/env.sh
umask 077
mkdir -p ~/.config/catenary/release && cd ~/.config/catenary/release
openssl rand -hex 24 | tr -d '\n' > store-password
keytool -genkeypair -v -keystore upload-keystore.jks -storetype PKCS12 \
  -alias upload -keyalg RSA -keysize 4096 -validity 10000 \
  -dname "CN=Catenary" -storepass:file store-password
base64 -w0 upload-keystore.jks > upload-keystore.b64
```

PKCS12 has one password for the store and the key. This is the upload key, not the app signing key: Play App Signing holds that one, and a lost upload key can be reset in the Play Console.

## 2 · Store it in Signet and send it to GitHub

```sh
cd ~/.config/catenary/release
signet set --project catenary --name ANDROID_KEYSTORE_BASE64   < upload-keystore.b64
signet set --project catenary --name ANDROID_KEYSTORE_PASSWORD < store-password
printf '%s' upload | signet set --project catenary --name ANDROID_KEY_ALIAS
signet set --project catenary --name ANDROID_KEY_PASSWORD      < store-password
for n in ANDROID_KEYSTORE_BASE64 ANDROID_KEYSTORE_PASSWORD ANDROID_KEY_ALIAS ANDROID_KEY_PASSWORD; do
  signet target add --secret "catenary/$n" --gh-repo Einlanzerous/catenary
  signet sync --secret "catenary/$n"
done
rm upload-keystore.b64 store-password
```

Keep `upload-keystore.jks` somewhere backed up.

## 3 · Create the app in the Play Console

In <https://play.google.com/console>: **Create app** — name *Catenary*, app, free. Then under **Testing → Internal testing → Testers**, create or pick an email list with the testers in it.

## 4 · First upload, by hand

Google requires the first bundle to be uploaded in the console; it claims the package name. Once the secrets are in place, build it on an existing tag that contains this workflow, and download it:

```sh
gh workflow run mobile-release.yml -R Einlanzerous/catenary -f tag=vX.Y.Z
gh run watch -R Einlanzerous/catenary
gh run download -R Einlanzerous/catenary -n catenary-vX.Y.Z-aab -D ~/Downloads/catenary-aab
```

**Testing → Internal testing → Create new release**: accept Play App Signing, upload `app-release.aab`, then **Save → Review → Start rollout**. Send testers the opt-in link from the *Testers* tab.

## 5 · Automatic uploads

Give a Play service account permission to release this app to testing tracks (**Users and permissions → Invite new users**, the service account's address, app *Catenary*, *Release apps to testing tracks*). The account Argosy and Lyceum use will do; otherwise create one in Google Cloud with the *Google Play Android Developer API* enabled, and download a JSON key.

```sh
signet set --project catenary --name PLAY_SERVICE_ACCOUNT_JSON < service-account.json
signet target add --secret catenary/PLAY_SERVICE_ACCOUNT_JSON --gh-repo Einlanzerous/catenary
signet sync --secret catenary/PLAY_SERVICE_ACCOUNT_JSON
rm service-account.json
```

From then on every release tag reaches the track with no further steps. While the app is still a draft in the console, the API refuses a completed release, so do step 4 first.
